package managed

import (
	"net/url"

	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

var ErrTorrentClientUnavailable = errors.New("torrent download client unavailable")

const (
	IndexerSearchTTL = time.Hour
)

type SearchResult[T any] struct {
	Row      *ent.Indexer
	Releases []model.Release
	Outcome  acquisition.Outcome
	Err      error
	Offers   []T
}

// automaticPurpose reports a search that grabs on its own: an automatic or
// a backlog search. The two differ only in the budget class they spend.
func AutomaticPurpose(purpose string) bool { return purpose == "automatic" || purpose == "backlog" }

func IndexerOutcome(err error, count int) acquisition.Outcome {
	outcome := acquisition.Outcome{Outcome: "ok", Count: count}
	if err != nil {
		outcome.Outcome = "error"
		outcome.Class = "transient"
		var upstream *acquisition.RequestError
		if errors.As(err, &upstream) {
			outcome.Class, outcome.RetryAt = upstream.Class, upstream.RetryAt
			if upstream.Class == "budget_denied" {
				outcome.Outcome = "budget_denied"
			}
		}
		if errors.Is(err, context.DeadlineExceeded) {
			outcome.Class = "timeout"
		}
	}
	return outcome
}

func ManagedResultIndexer(resultID string) string {
	raw, ok := strings.CutPrefix(resultID, "managed:")
	id, hash, found := strings.Cut(raw, ":")
	if !ok || !found || len(hash) != 64 {
		return ""
	}
	if _, err := uuid.Parse(id); err != nil {
		return ""
	}
	return id
}

func ManagedSearchResults(ctx context.Context, catalog *ent.Client, searchID, indexerID string, torrentConfigured ...bool) ([]model.Release, error) {
	return ManagedSearchResultsAt(ctx, catalog, searchID, indexerID, time.Now(), torrentConfigured...)
}

func ManagedSearchResultsAt(ctx context.Context, catalog *ent.Client, searchID, indexerID string, now time.Time, torrentConfigured ...bool) ([]model.Release, error) {
	query := catalog.IndexerSearch.Query().Where(indexersearch.SearchIDEQ(searchID), indexersearch.ExpiresAtGT(now))
	if indexerID != "" {
		query.Where(indexersearch.IndexerIDEQ(indexerID))
	}
	rows, err := query.WithIndexer().All(ctx)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(rows, func(left, right *ent.IndexerSearch) int {
		if left.Edges.Indexer != nil && right.Edges.Indexer != nil && left.Edges.Indexer.Priority != right.Edges.Indexer.Priority {
			return left.Edges.Indexer.Priority - right.Edges.Indexer.Priority
		}
		return strings.Compare(left.IndexerID, right.IndexerID)
	})
	var releases []model.Release
	for _, row := range rows {
		if row.Edges.Indexer == nil {
			continue
		}
		for _, release := range row.Releases {
			// Legacy search JSON can carry the torrent verdict reason without a protocol.
			if release.Protocol == model.ProtocolTorrent || row.Edges.Indexer.Driver == indexer.DriverTorznab ||
				slices.Contains(release.Reasons, acquisition.TorrentClientUnavailable) {
				release.Protocol = model.ProtocolTorrent
				if len(torrentConfigured) == 0 || !torrentConfigured[0] {
					acquisition.RejectTorrent(&release)
				}
			} else if release.Protocol == "" {
				release.Protocol = model.ProtocolUsenet
			}
			releases = append(releases, release)
		}
	}
	return releases, nil
}

func (app *Service) FetchIndexerNZB(ctx context.Context, download *ent.Download) ([]byte, error) {
	if ManagedResultIndexer(download.ReleaseID) == "" {
		return app.LegacyIndexer().Fetch(ctx, download.NzbURL)
	}
	return app.FetchManagedPayload(ctx, download, false)
}

func (app *Service) FetchManagedPayload(ctx context.Context, download *ent.Download, torrent bool) ([]byte, error) {
	id := ManagedResultIndexer(download.ReleaseID)
	row, err := ReadIndexer(ctx, app.store.Catalog, id)
	if err != nil {
		return nil, err
	}
	return app.FetchIndexerPayload(ctx, row, download.NzbURL, torrent)
}

func (app *Service) FetchIndexerPayload(ctx context.Context, row *ent.Indexer, rawURL string, torrent bool) ([]byte, error) {
	if torrent != (IndexerProtocol(row) == model.ProtocolTorrent) {
		return nil, ErrTorrentClientUnavailable
	}
	facet := row.Edges.State.Facets["grab"]
	if IndexerFacetBlocked(facet, time.Now()) {
		return nil, &acquisition.RequestError{Class: facet.Class, RetryAt: facet.Until}
	}
	client, err := app.OutboundIndexer(ctx, row, "grab")
	if err != nil {
		return nil, err
	}
	defer client.CloseIdleConnections()
	var data []byte
	fetchErr := app.IndexerRequest(ctx, row, "grab", func() error {
		var err error
		if torrent {
			data, err = client.FetchTorrent(ctx, rawURL)
		} else {
			data, err = client.FetchNZB(ctx, rawURL)
		}
		return err
	})
	if err := app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := CurrentIndexer(ctx, tx.Catalog, row); err != nil {
			return err
		}
		return app.RecordIndexerOutcome(ctx, tx, row.Edges.State.ID, "grab", fetchErr)
	}); err != nil {
		return nil, err
	}
	return data, fetchErr
}

func SearchIndexer[T any](ctx context.Context, app *Service, row *ent.Indexer, purpose string, scope []int,
	plan func(acquisition.Caps, []int) []url.Values, unsupported string,
	admit func(context.Context, acquisition.Release, *SearchResult[T]),
) SearchResult[T] {
	result := SearchResult[T]{Row: row, Releases: []model.Release{}}
	if (purpose == "interactive" && !row.EnableInteractiveSearch) ||
		(AutomaticPurpose(purpose) && !row.EnableAutoSearch) || len(scope) == 0 {
		result.Outcome = acquisition.Outcome{Outcome: "skipped", Reason: "facet_or_scope_disabled"}
		return result
	}
	state := row.Edges.State
	if state != nil && IndexerFacetBlocked(state.Facets["search"], time.Now()) {
		result.Outcome = acquisition.Outcome{Outcome: "skipped", Reason: "facet_unavailable",
			Class: state.Facets["search"].Class, RetryAt: state.Facets["search"].Until}
		return result
	}
	caps, err := app.IndexerCaps(ctx, row, purpose, false)
	if err != nil {
		result.Outcome, result.Err = IndexerOutcome(err, 0), err
		return result
	}
	client, err := app.OutboundIndexer(ctx, row, purpose)
	if err != nil {
		result.Outcome, result.Err = IndexerOutcome(err, 0), err
		return result
	}
	defer client.CloseIdleConnections()
	categories := acquisition.ExpandCategories(scope, caps)
	queries := plan(caps, categories)
	if len(queries) == 0 {
		result.Outcome = acquisition.Outcome{Outcome: "skipped", Reason: unsupported}
		return result
	}
	for _, query := range queries {
		releases, _, err := app.IndexerPages(ctx, row, client, purpose, caps, query, categories, nil)
		for _, release := range releases {
			admit(ctx, release, &result)
		}
		if err != nil || len(result.Releases) > 0 {
			result.Outcome, result.Err = IndexerOutcome(err, len(result.Releases)), err
			return result
		}
	}
	result.Outcome = IndexerOutcome(nil, 0)
	return result
}
func LoadSearch(ctx context.Context, catalog *ent.Client, searchID string) (*ent.Search, map[string]bool, error) {
	search, err := catalog.Search.Get(ctx, searchID)
	if err != nil {
		return nil, nil, err
	}
	prior, err := catalog.IndexerSearch.Query().Where(indexersearch.SearchIDEQ(search.ID)).All(ctx)
	if err != nil {
		return nil, nil, err
	}
	complete := make(map[string]bool, len(prior))
	for _, item := range prior {
		complete[item.IndexerID] = true
	}

	return search, complete, nil
}

func CollectSearch[T any](ctx context.Context, rows []*ent.Indexer, complete map[string]bool,
	query func(context.Context, *ent.Indexer) SearchResult[T],
	record func(context.Context, SearchResult[T]) error,
) error {
	results := make(chan SearchResult[T], len(rows))
	pending := 0
	for _, row := range rows {
		if complete[row.ID] {
			continue
		}
		pending++
		go func() {
			probeCtx, cancel := context.WithTimeout(ctx, 24*time.Second)
			defer cancel()
			results <- query(probeCtx, row)
		}()
	}
	var firstErr error
	for range pending {
		result := <-results
		if ctx.Err() != nil || firstErr != nil {
			continue
		}
		firstErr = record(ctx, result)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return firstErr

}

func RecordSearch[T any](ctx context.Context, tx *store.Tx, search *ent.Search, result *SearchResult[T], service *Service) error {
	if err := CurrentIndexer(ctx, tx.Catalog, result.Row); errors.Is(err, ErrIndexerChanged) {
		result.Releases, result.Offers = []model.Release{}, nil
		result.Outcome = acquisition.Outcome{Outcome: "skipped", Reason: "settings_changed"}
		result.Err = nil
	} else if err != nil {
		return err
	}
	state, err := IndexerState(ctx, tx.Catalog, result.Row.ID)
	if err != nil && !ent.IsNotFound(err) {
		return err
	}
	if state != nil {
		if result.Outcome.Outcome != "skipped" {
			if err := service.RecordIndexerOutcome(ctx, tx, state.ID, "search", result.Err); err != nil {
				return err
			}
		}
		if err := tx.Catalog.IndexerSearch.Create().SetSearchID(search.ID).SetIndexerID(result.Row.ID).
			SetExpiresAt(search.CreatedAt.Add(IndexerSearchTTL)).SetReleases(result.Releases).
			SetOutcome(result.Outcome).Exec(ctx); err != nil {
			return err
		}
	}

	return nil
}

func PublishSearchResult(ctx context.Context, tx *store.Tx, searchID, indexerID, requester string, outcome acquisition.Outcome) error {
	payload := struct {
		Type      string `json:"type"`
		SearchID  string `json:"searchId"`
		IndexerID string `json:"indexerId"`
		UserID    string `json:"_userId,omitempty"`
		acquisition.Outcome
	}{"search.indexer_completed", searchID, indexerID, requester, outcome}
	return tx.Publish(ctx, "searches", "search.indexer_completed", payload)
}

// ReleaseIndexer resolves the current settings for a saved selection.
// Legacy releases and releases from a removed indexer have no hints.
func ReleaseIndexer(ctx context.Context, catalog *ent.Client, releaseID string) (*ent.Indexer, error) {
	id := ManagedResultIndexer(releaseID)
	if id == "" {
		return nil, nil
	}
	row, err := catalog.Indexer.Get(ctx, id)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	return row, err
}
