package app

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpx"
	"github.com/gpdl49/bonnyread/internal/notify/contract"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/store/ent/indexersearch"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvsearch"
	"github.com/gpdl49/bonnyread/internal/store/model"
)

const tvGrabPermission = "library:execute:grab"

func (app *App) grabTVRelease(ctx context.Context, tx *store.Tx, search *ent.TVSearch, resultID string) (httpapi.Reply, error) {
	candidate, indexerID, err := readTVGrabResult(ctx, tx.Catalog, search, resultID, time.Now().UTC())
	if err != nil {
		return httpapi.Reply{}, err
	}
	slot := search.Edges.ItemSlot
	if !eligibleTVSearch(slot, app.clock()) {
		return httpapi.Reply{}, problem(http.StatusConflict, "conflict", "This TV episode has no eligible acquisition slot.")
	}
	if err := app.revalidateTVGrab(ctx, tx.Catalog, slot, candidate, indexerID); err != nil {
		return httpapi.Reply{}, err
	}
	row, created, err := tx.ClaimTVGrab(ctx, slot.ID, candidate)
	if err != nil {
		return httpapi.Reply{}, tvGrabClaimProblem(err)
	}
	if !created {
		// Never enqueue another submission for an active download. The first
		// job may already have completed while observation is still running.
		jobs, err := app.store.Queue.JobListTx(ctx, tx.SQL, river.NewJobListParams().Kinds((workArgs{}).Kind()).First(1).Where(
			`args ->> 'action' = @action AND args ->> 'target' = @target`,
			river.NamedArgs{"action": tvSubmitAction, "target": row.ID}))
		if err != nil {
			return httpapi.Reply{}, err
		}
		if len(jobs.Jobs) == 0 {
			return httpapi.Reply{}, problem(http.StatusConflict, "conflict", "This release is already tracked by a TV download.")
		}
		return acceptedJob(jobs.Jobs[0])
	}
	if err := publishTVDownload(ctx, tx, row, "created"); err != nil {
		return httpapi.Reply{}, err
	}
	owner := requestPrincipal(ctx).UserID
	job, err := app.enqueue(ctx, tx, workArgs{Action: tvSubmitAction, Target: row.ID, Owner: app.server.OwnerName, Requester: owner}, 0)
	if err != nil {
		return httpapi.Reply{}, err
	}
	if err := notifyTVDownload(ctx, tx, contract.Grabbed, row, slot, owner, nil); err != nil {
		return httpapi.Reply{}, err
	}
	return acceptedJob(job)
}

func readTVGrabResult(ctx context.Context, catalog *ent.Client, search *ent.TVSearch, resultID string, now time.Time) (model.Release, string, error) {
	var empty model.Release
	if !search.CreatedAt.Add(indexerSearchTTL).After(now) {
		return empty, "", problem(http.StatusUnprocessableEntity, "search_expired", "Start a new search before grabbing a release.")
	}
	if search.State != tvsearch.StateSucceeded {
		return empty, "", problem(http.StatusConflict, "conflict", "Search results are unavailable.")
	}
	indexerID := managedResultIndexer(resultID)
	key := strings.TrimPrefix(resultID, "managed:"+indexerID+":")
	if _, err := hex.DecodeString(key); indexerID == "" || err != nil {
		return empty, "", problem(http.StatusNotFound, "not_found", "Release not found.")
	}
	stored, err := catalog.IndexerSearch.Query().Where(indexersearch.SearchIDEQ(search.ID), indexersearch.IndexerIDEQ(indexerID)).
		WithIndexer().Only(ctx)
	if err != nil {
		return empty, "", notFound(err, "Release not found.")
	}
	if !stored.ExpiresAt.After(now) {
		return empty, "", problem(http.StatusUnprocessableEntity, "search_expired", "Start a new search before grabbing a release.")
	}
	i := slices.IndexFunc(stored.Releases, func(release model.Release) bool { return release.ID == resultID })
	if i < 0 {
		return empty, "", problem(http.StatusNotFound, "not_found", "Release not found.")
	}
	result := stored.Releases[i]
	if stored.Edges.Indexer == nil || stored.Edges.Indexer.Driver != indexer.DriverNewznab || result.Protocol != model.ProtocolUsenet {
		return empty, "", problem(http.StatusConflict, "protocol_unsupported", "TV grab requires a managed Newznab release.")
	}
	if !result.Accepted {
		return empty, "", problem(http.StatusUnprocessableEntity, "release_rejected", "The search rejected this release.")
	}
	link, err := safeTVNZBURL(stored.Edges.Indexer, result.NZBURL)
	if err != nil {
		return empty, "", err
	}
	result.NZBURL = link
	return result, indexerID, nil
}

// An NZB URL is persisted for the worker, which must independently validate
// the current origin on fetch. The URL contains no indexer credentials.
func safeTVNZBURL(row *ent.Indexer, raw string) (string, error) {
	refusal := problem(http.StatusUnprocessableEntity, "invalid_release_url", "This release has no usable NZB URL for the configured indexer.")
	base, baseErr := url.Parse(row.BaseURL)
	link, linkErr := url.Parse(raw)
	if baseErr != nil || linkErr != nil || link.Opaque != "" || link.Hostname() == "" ||
		(link.Scheme != "http" && link.Scheme != "https") || link.Scheme != base.Scheme ||
		!strings.EqualFold(link.Host, base.Host) || link.User != nil || strings.Contains(raw, "#") {
		return "", refusal
	}
	query, err := url.ParseQuery(link.RawQuery)
	if err != nil {
		return "", refusal
	}
	for name := range query {
		switch strings.ToLower(name) {
		case "apikey", "api_key", "access_token", "token", "auth", "authorization", "password", "passkey", "secret":
			return "", refusal
		}
	}
	redact := httpx.Redactor(row.APIKey)
	decoded, err := url.QueryUnescape(raw)
	if err != nil || redact(raw) != raw || redact(decoded) != decoded {
		return "", refusal
	}
	return link.String(), nil
}

func (app *App) revalidateTVGrab(ctx context.Context, catalog *ent.Client, slot *ent.ItemSlot, candidate model.Release, indexerID string) error {
	placement := slot.Edges.TitleSlot
	series, err := tvSeriesRecord(ctx, catalog, valueOf(placement.Edges.Title.EntityID))
	if err != nil {
		return err
	}
	// Revalidate the exact current identity: a refresh may have changed the
	// numbers or the air date since the search, or added an episode that now
	// shares the air date.
	if err := checkTVDailyIdentity(ctx, catalog, slot); errors.Is(err, errTVDailyAmbiguous) {
		return tvDailyAmbiguousProblem()
	} else if err != nil {
		return err
	}
	eval, err := loadTVSearchEvaluation(ctx, catalog, slot, tvEpisodeCriteria(slot, series.Edges.Entity.Title, 0))
	if err != nil {
		return err
	}
	blocklist, err := loadBlocklist(ctx, catalog, time.Now())
	if err != nil {
		return err
	}
	eval.target.Blocklisted = blocklist.lookup
	root, err := catalog.RootFolder.Get(ctx, placement.RootFolderID)
	if err != nil {
		return notFound(err, "TV library root not found.")
	}
	issue, free := inspectRoot(root)
	if issue != "" {
		return problem(http.StatusConflict, "conflict", "The configured TV library directory is unavailable.")
	}
	eval.target.FreeSpace = []evaluate.Space{{Location: "library", Available: free}}
	checked := eval.searchVerdict(ctx, candidate.ID, indexerID, acquisition.Release{
		Title: candidate.Title, Size: candidate.SizeBytes, Protocol: candidate.Protocol, Download: candidate.NZBURL,
	})
	switch {
	case checked.Accepted:
		return nil
	case hasFailedFinding(checked, evaluate.Blocklisted):
		return errReleaseBlocked
	case hasFailedFinding(checked, evaluate.FreeSpace):
		return problem(http.StatusUnprocessableEntity, "minimum_free_space", "There is insufficient free space for this release.")
	default:
		return problem(http.StatusUnprocessableEntity, "release_rejected", "The current TV episode and profile rejected this release.")
	}
}

func tvGrabClaimProblem(err error) error {
	switch {
	case errors.Is(err, store.ErrTVSlotBusy):
		return problem(http.StatusConflict, "conflict", "Another download is active for this TV episode.")
	case errors.Is(err, store.ErrTVReleaseUsed), errors.Is(err, store.ErrTVDownloadRestored):
		return problem(http.StatusConflict, "conflict", "This release is already tracked by a TV download.")
	case errors.Is(err, store.ErrTVSlotNotEligible), errors.Is(err, store.ErrTVMonitoringRootUnavailable),
		errors.Is(err, store.ErrTVMonitoringSlotUnavailable), errors.Is(err, store.ErrTVMonitoringProfileUnavailable),
		errors.Is(err, store.ErrTVMonitoringPathInvalid), errors.Is(err, store.ErrTVRootKindMismatch), errors.Is(err, store.ErrTVRootSlotMismatch):
		return problem(http.StatusConflict, "conflict", "This TV episode has no eligible acquisition slot.")
	case errors.Is(err, store.ErrTVReleaseInvalid):
		return problem(http.StatusUnprocessableEntity, "release_rejected", "The stored release is unavailable for TV acquisition.")
	default:
		return err
	}
}
