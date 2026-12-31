package managed

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexerstate"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/definitions"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/engine"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersession"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/torrentclient"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func ReadIndexer(ctx context.Context, catalog *ent.Client, id string) (*ent.Indexer, error) {
	row, err := catalog.Indexer.Query().Where(indexer.IDEQ(id)).WithState().Only(ctx)
	return row, notFound(err, "Indexer not found.")
}

func (app *Service) GetIndexer(ctx context.Context, id string) (*ent.Indexer, error) {
	return ReadIndexer(ctx, app.store.Catalog, id)
}

func (app *Service) CreateIndexer(ctx context.Context, input IndexerInput) (*ent.Indexer, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	row := &ent.Indexer{
		ID: id.String(), Name: valueOr(input.Name, ""), BaseURL: valueOr(input.BaseURL, ""), Driver: valueOr(input.Driver, ""),
		Priority: valueOr(input.Priority, 25), EnableInteractiveSearch: valueOr(input.EnableInteractiveSearch, true),
		EnableAutoSearch: valueOr(input.EnableAutoSearch, true), EnableRss: valueOr(input.EnableRss, false),
		MovieCategories: valueOr(input.MovieCategories, []int{2000}), Tags: valueOr(input.Tags, []string{}),
		RssIntervalMinutes: valueOr(input.RssIntervalMinutes, 15), SearchParameters: input.SearchParameters,
		Limits: valueOr(input.Limits, acquisition.Limits{QueryWindow: "day", GrabWindow: "day", MinIntervalSeconds: 1}),
	}
	applyIndexerHints(row, input)
	if row.SearchParameters == nil {
		row.SearchParameters = map[string][]string{}
	}
	row.APIKey = valueOr(input.APIKey, "")
	row.DefinitionID = valueOr(input.DefinitionID, "")
	row.Settings = valueOr(input.Settings, map[string]string{})
	row.DefinitionPin = valueOr(input.DefinitionPin, "")
	row.IrcDefinitionID = valueOr(input.IrcDefinitionID, "")
	row.EnableIrc = valueOr(input.EnableIrc, false)
	row.IrcSettings = valueOr(input.IrcSettings, map[string]string{})
	if err := validateIndexer(row); err != nil {
		return nil, err
	}
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if err := checkIndexerHint(ctx, tx.Catalog, row); err != nil {
			return err
		}
		create := tx.Catalog.Indexer.Create().SetID(row.ID).SetName(row.Name).SetBaseURL(row.BaseURL).SetDriver(row.Driver).
			SetAPIKey(row.APIKey).SetPriority(row.Priority).SetEnableInteractiveSearch(row.EnableInteractiveSearch).
			SetEnableAutoSearch(row.EnableAutoSearch).SetEnableRss(row.EnableRss).SetMovieCategories(row.MovieCategories).
			SetTags(row.Tags).SetRssIntervalMinutes(row.RssIntervalMinutes).SetSearchParameters(row.SearchParameters).
			SetLimits(row.Limits).SetDefinitionID(row.DefinitionID).SetSettings(row.Settings).SetDefinitionPin(row.DefinitionPin).
			SetIrcDefinitionID(row.IrcDefinitionID).SetEnableIrc(row.EnableIrc).SetIrcSettings(row.IrcSettings).
			SetNillableDownloadClientHint(row.DownloadClientHint)
		if row.TvCategories != nil {
			create.SetTvCategories(row.TvCategories)
		}
		if row.TorrentPolicy != nil {
			create.SetTorrentPolicy(row.TorrentPolicy)
		}
		if err := create.Exec(ctx); err != nil {
			return err
		}
		if err := checkIndexerDefinition(ctx, tx.Catalog, row, true); err != nil {
			return err
		}
		if err := app.checkIndexerIRCDefinition(ctx, tx.Catalog, row); err != nil {
			return err
		}
		used, err := definitionSHA(ctx, tx.Catalog, row)
		if err != nil {
			return err
		}
		if err := tx.Catalog.IndexerState.Create().SetIndexerID(row.ID).SetDefinitionUsed(used).Exec(ctx); err != nil {
			return err
		}
		if err := app.SyncIndexerSchedule(ctx, tx, row); err != nil {
			return err
		}
		return publishIndexerChange(ctx, tx, audit, row.ID, "created")
	})
	if err != nil {
		return nil, err
	}
	app.wakeIRC()
	return app.GetIndexer(ctx, row.ID)
}

func (app *Service) UpdateIndexer(ctx context.Context, id, tag string, input IndexerInput) (*ent.Indexer, error) {
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := ReadIndexer(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if err := checkIndexerTag(row, tag); err != nil {
			return err
		}
		row.Name = valueOr(input.Name, row.Name)
		row.BaseURL = valueOr(input.BaseURL, row.BaseURL)
		row.Driver = valueOr(input.Driver, row.Driver)
		row.Priority = valueOr(input.Priority, row.Priority)
		row.EnableInteractiveSearch = valueOr(input.EnableInteractiveSearch, row.EnableInteractiveSearch)
		row.EnableAutoSearch = valueOr(input.EnableAutoSearch, row.EnableAutoSearch)
		row.EnableRss = valueOr(input.EnableRss, row.EnableRss)
		row.MovieCategories = valueOr(input.MovieCategories, row.MovieCategories)
		applyIndexerHints(row, input)
		row.Tags = valueOr(input.Tags, row.Tags)
		row.RssIntervalMinutes = valueOr(input.RssIntervalMinutes, row.RssIntervalMinutes)
		row.Limits = valueOr(input.Limits, row.Limits)
		if input.SearchParameters != nil {
			row.SearchParameters = input.SearchParameters
		}
		row.APIKey = valueOr(input.APIKey, row.APIKey)
		// A pin names a body of one definition, so choosing another clears it.
		if input.DefinitionID != nil && *input.DefinitionID != row.DefinitionID {
			row.DefinitionPin = ""
		}
		row.DefinitionID = valueOr(input.DefinitionID, row.DefinitionID)
		row.DefinitionPin = valueOr(input.DefinitionPin, row.DefinitionPin)
		if input.Settings != nil {
			row.Settings = *input.Settings
		}
		row.IrcDefinitionID = valueOr(input.IrcDefinitionID, row.IrcDefinitionID)
		row.EnableIrc = valueOr(input.EnableIrc, row.EnableIrc)
		if input.IrcSettings != nil {
			row.IrcSettings = *input.IrcSettings
		}
		if err := validateIndexer(row); err != nil {
			return err
		}
		if err := checkIndexerDefinition(ctx, tx.Catalog, row, false); err != nil {
			return err
		}
		if err := app.checkIndexerIRCDefinition(ctx, tx.Catalog, row); err != nil {
			return err
		}
		if err := checkIndexerHint(ctx, tx.Catalog, row); err != nil {
			return err
		}
		update := row.Update().SetName(row.Name).SetBaseURL(row.BaseURL).SetDriver(row.Driver).SetAPIKey(row.APIKey).
			SetPriority(row.Priority).SetEnableInteractiveSearch(row.EnableInteractiveSearch).SetEnableAutoSearch(row.EnableAutoSearch).
			SetEnableRss(row.EnableRss).SetMovieCategories(row.MovieCategories).SetTags(row.Tags).
			SetRssIntervalMinutes(row.RssIntervalMinutes).SetSearchParameters(row.SearchParameters).SetLimits(row.Limits).
			SetDefinitionID(row.DefinitionID).SetSettings(row.Settings).SetDefinitionPin(row.DefinitionPin).
			SetIrcDefinitionID(row.IrcDefinitionID).SetEnableIrc(row.EnableIrc).SetIrcSettings(row.IrcSettings).AddVersion(1)
		if input.TVCategories != nil {
			update.SetTvCategories(row.TvCategories)
		}
		if input.TorrentPolicy != nil {
			if row.TorrentPolicy == nil {
				update.ClearTorrentPolicy()
			} else {
				update.SetTorrentPolicy(row.TorrentPolicy)
			}
		}
		if input.DownloadClientHint != nil {
			if row.DownloadClientHint == nil {
				update.ClearDownloadClientHint()
			} else {
				update.SetDownloadClientHint(*row.DownloadClientHint)
			}
		}
		if err := update.Exec(ctx); err != nil {
			return err
		}
		used, err := definitionSHA(ctx, tx.Catalog, row)
		if err != nil {
			return err
		}
		// The user's own change is not a "definition changed" notice.
		if err := row.Edges.State.Update().ClearCaps().ClearCapsFetchedAt().
			SetDefinitionUsed(used).ClearDefinitionChangedAt().
			SetFacets(map[string]acquisition.FacetState{}).Exec(ctx); err != nil {
			return err
		}
		if err := app.SyncIndexerSchedule(ctx, tx, row); err != nil {
			return err
		}
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, IndexerCapsArgs{ID: id, Version: row.Version + 1}, nil); err != nil {
			return err
		}
		return publishIndexerChange(ctx, tx, audit, id, "updated")
	})
	if err != nil {
		return nil, err
	}
	app.wakeIRC()
	return app.GetIndexer(ctx, id)
}

func (app *Service) DeleteIndexer(ctx context.Context, id, tag string) error {
	defer app.wakeIRC()
	if err := app.deleteIndexer(ctx, id, tag); err != nil {
		return err
	}
	app.queryMemo.deleteIndexer(id)
	// The indexer's spacing, budgets and cooldown go with it.
	if err := app.RateLimiter().DeleteKey(context.WithoutCancel(ctx), IndexerRateKey(id)); err != nil {
		slog.WarnContext(ctx, "Could not delete the rate key of a deleted indexer", "indexer", id, "error", err)
	}
	return nil
}

func (app *Service) deleteIndexer(ctx context.Context, id, tag string) error {
	return app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := ReadIndexer(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if err := checkIndexerTag(row, tag); err != nil {
			return err
		}
		if _, err := tx.Catalog.IndexerSession.Delete().Where(indexersession.IndexerIDEQ(id)).Exec(ctx); err != nil {
			return err
		}
		if _, err := tx.Catalog.PendingGrab.Delete().Where(pendinggrab.IndexerIDEQ(id)).Exec(ctx); err != nil {
			return err
		}
		if err := tx.Catalog.Indexer.DeleteOneID(id).Exec(ctx); err != nil {
			return err
		}
		if err := app.schedules().DeleteOwner(ctx, tx, "indexer", id); err != nil {
			return err
		}
		return publishIndexerChange(ctx, tx, audit, id, "deleted")
	})
}

func (app *Service) TestIndexer(ctx context.Context, id string) (*ent.Indexer, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	row, err := ReadIndexer(ctx, app.store.Catalog, id)
	if err != nil {
		return nil, err
	}
	_, err = app.IndexerCaps(ctx, row, "interactive", true)
	if err != nil {
		var provider *acquisition.RequestError
		switch {
		case errors.Is(err, ErrIndexerChanged):
			err = problem(409, "conflict", "The indexer changed during the test.")
		case errors.As(err, &provider) && provider.Class == "auth":
			err = problem(422, "upstream_auth_failed", "The indexer rejected its credentials.")
		case errors.As(err, &provider) && (provider.Class == "rate_limited" || provider.Class == "budget_denied" || provider.Class == "spacing"):
			err = &IndexerTestLimited{RetryAt: provider.RetryAt}
		default:
			err = problem(503, "provider_unavailable", "Could not read indexer capabilities.")
		}
		return nil, err
	}
	if row.Driver == indexer.DriverCardigann {
		// Cardigann capabilities come from the definition, so the test logs
		// in to check the credentials (ACQ-121, ACQ-122).
		if err := app.testCardigannLogin(ctx, row); err != nil {
			return nil, err
		}
	}
	if row.Driver == indexer.DriverNative {
		if err := app.testNativeIndexer(ctx, row); err != nil {
			return nil, err
		}
	}
	if row.Driver == indexer.DriverRss {
		if err := app.testRSSIndexer(ctx, row); err != nil {
			return nil, err
		}
	}
	return app.GetIndexer(ctx, id)
}

func IndexerETag(row *ent.Indexer) string {
	tag := strconv.Itoa(row.Version)
	if state := row.Edges.State; state != nil && state.CapsFetchedAt != nil {
		tag += "-" + strconv.FormatInt(state.CapsFetchedAt.UnixNano(), 10)
	}
	// Deleting a hinted client clears the foreign key without a settings edit.
	if row.DownloadClientHint != nil {
		tag += "-client"
	}
	return strconv.Quote(tag)
}

func checkIndexerTag(row *ent.Indexer, tag string) error {
	if tag == "" {
		return problem(428, "precondition_required", "Send the indexer ETag in If-Match.")
	}
	current := IndexerETag(row)
	for match := range strings.SplitSeq(tag, ",") {
		if strings.TrimSpace(match) == current {
			return nil
		}
	}
	return &IndexerPrecondition{ETag: current}
}

func applyIndexerHints(row *ent.Indexer, input IndexerInput) {
	row.TvCategories = valueOr(input.TVCategories, row.TvCategories)
	row.TorrentPolicy = valueOr(input.TorrentPolicy, row.TorrentPolicy)
	row.DownloadClientHint = valueOr(input.DownloadClientHint, row.DownloadClientHint)
}

func checkIndexerHint(ctx context.Context, catalog *ent.Client, row *ent.Indexer) error {
	if row.DownloadClientHint == nil {
		return nil
	}
	exists, err := catalog.TorrentClient.Query().Where(torrentclient.IDEQ(*row.DownloadClientHint)).Exist(ctx)
	if err != nil {
		return err
	}
	if !exists {
		return problem(400, "validation_failed", "Choose an existing torrent client.")
	}
	return nil
}

func validateIndexer(row *ent.Indexer) error {
	if len(row.TvCategories) > 100 {
		return problem(400, "validation_failed", "Enter at most 100 TV categories.")
	}
	seen := map[int]bool{}
	for _, category := range row.TvCategories {
		if category < 1 || seen[category] {
			return problem(400, "validation_failed", "Enter distinct positive TV category IDs.")
		}
		seen[category] = true
	}
	if policy := row.TorrentPolicy; policy != nil {
		if n := policy.MinSeeders; n != nil && (*n < 0 || *n > math.MaxInt32) {
			return problem(400, "validation_failed", "Enter a minimum seeder count between 0 and 2147483647.")
		}
		if ratio := policy.SeedRatio; ratio != nil && (math.IsNaN(*ratio) || *ratio < 0 || *ratio > 100) {
			return problem(400, "validation_failed", "Enter a seed ratio between 0 and 100.")
		}
		for _, seconds := range []*int64{policy.SeedSeconds, policy.PackSeedSeconds} {
			if seconds != nil && (*seconds < 0 || *seconds > 31536000) {
				return problem(400, "validation_failed", "Enter a seed time between 0 and 31536000 seconds.")
			}
		}
	}

	row.Name = strings.TrimSpace(row.Name)
	row.BaseURL = strings.TrimSpace(row.BaseURL)
	if row.Name == "" {
		return problem(400, "validation_failed", "Enter an indexer name.")
	}
	if indexer.DriverValidator(row.Driver) != nil {
		return problem(400, "validation_failed", "Choose Newznab, Torznab, Cardigann, RSS or a native driver.")
	}
	switch row.Driver {
	case indexer.DriverCardigann:
		if row.DefinitionID == "" {
			return problem(400, "validation_failed", "Choose a Cardigann definition.")
		}
		row.APIKey = ""
	case indexer.DriverNative:
		if err := validateNativeIndexer(row); err != nil {
			return err
		}
		row.APIKey = ""
	case indexer.DriverRss:
		if err := validateRSSIndexer(row); err != nil {
			return err
		}
		row.APIKey = ""
	default:
		if row.DefinitionID != "" || len(row.Settings) > 0 {
			return problem(400, "validation_failed", "Definition settings apply only to Cardigann, native and RSS indexers.")
		}
	}
	if row.DefinitionPin != "" && row.Driver != indexer.DriverCardigann {
		return problem(400, "validation_failed", "Only Cardigann indexers can pin a definition.")
	}
	if row.EnableIrc && row.IrcDefinitionID == "" {
		return problem(400, "validation_failed", "Choose an IRC definition before enabling IRC.")
	}
	if len(row.IrcSettings) > 32 {
		return problem(400, "validation_failed", "Enter at most 32 IRC settings.")
	}
	for name, value := range row.IrcSettings {
		if len(name) > 128 || len(value) > 4096 || strings.ContainsAny(name, "\r\n") || strings.ContainsAny(value, "\r\n") {
			return problem(400, "validation_failed", "Enter shorter IRC settings on one line.")
		}
		if value != "" && len(value) >= 8 && (strings.Contains(row.Name, value) || strings.Contains(row.BaseURL, value)) {
			return problem(400, "validation_failed", "Enter credentials only in the IRC settings.")
		}
	}
	if _, err := acquisition.NewIndexer(row.BaseURL, row.APIKey); err != nil {
		return problem(400, "validation_failed", "Enter an HTTP or HTTPS base URL without credentials, query or fragment.")
	}
	for name, value := range row.Settings {
		if len(name) > 128 || len(value) > 4096 || strings.ContainsAny(name, "\r\n") {
			return problem(400, "validation_failed", "Enter shorter definition settings.")
		}
		if value != "" && len(value) >= 8 && (strings.Contains(row.Name, value) || strings.Contains(row.BaseURL, value)) {
			return problem(400, "validation_failed", "Enter credentials only in the definition settings.")
		}
	}
	if row.APIKey != "" {
		// Prevent accidentally copying the credential into public settings.
		for _, value := range slices.Concat([]string{row.Name, row.BaseURL}, row.Tags) {
			if strings.Contains(value, row.APIKey) && (len(row.APIKey) >= 8 || value == row.APIKey) {
				return problem(400, "validation_failed", "Enter the API key only in the credential field.")
			}
		}
	}
	return nil
}

// syncIndexerSchedule keeps the indexer's RSS schedule in step with it, in
// the same transaction (PLT-046).
func (app *Service) SyncIndexerSchedule(ctx context.Context, tx *store.Tx, row *ent.Indexer) error {
	if !row.EnableRss {
		return app.schedules().Delete(ctx, tx, RSSScheduleKey(row.ID))
	}
	state, err := tx.Catalog.IndexerState.Query().Where(indexerstate.IndexerIDEQ(row.ID)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return err
	}
	return app.schedules().Put(ctx, tx, RSSSchedule(row, state != nil && IndexerIRCOK(state)))
}

// indexerIRCFacet is the facet the IRC announce listener keeps (ACQ-095).
const IndexerIRCFacet = "irc"

func IndexerIRCOK(state *ent.IndexerState) bool {
	return state.Facets[IndexerIRCFacet].State == "ok"
}

// SetIndexerIRCHealth records whether the indexer's IRC facet is ok and
// stretches or restores its RSS interval to match (×4 while ok). When the
// facet leaves ok, an RSS catch-up poll is enqueued at high priority
// (ACQ-095). It is the hook for the IRC announce listener.
func (app *Service) SetIndexerIRCHealth(ctx context.Context, indexerID string, ok bool) error {
	left := false
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		row, err := tx.Catalog.Indexer.Get(ctx, indexerID)
		if err != nil {
			return err
		}
		state, err := tx.Catalog.IndexerState.Query().Where(indexerstate.IndexerIDEQ(indexerID)).Only(ctx)
		if err != nil {
			return err
		}
		facets := make(map[string]acquisition.FacetState, len(state.Facets)+1)
		for name, facet := range state.Facets {
			facets[name] = facet
		}
		left = IndexerIRCOK(state) && !ok
		facet := facets[IndexerIRCFacet]
		if ok {
			facet.State, facet.LastSuccess = "ok", time.Now().UTC()
		} else {
			facet.State = "down"
		}
		facets[IndexerIRCFacet] = facet
		if err := tx.Catalog.IndexerState.UpdateOneID(state.ID).SetFacets(facets).Exec(ctx); err != nil {
			return err
		}
		return app.SyncIndexerSchedule(ctx, tx, row)
	})
	if err != nil || !left {
		return err
	}
	return app.CatchUpIndexerRSS(ctx, indexerID)
}

// CatchUpIndexerRSS enqueues an immediate RSS poll at high priority, for the
// IRC listener when announces may have been missed: the facet left ok or the
// network lease changed holder (ACQ-095). It does nothing when RSS is off.
func (app *Service) CatchUpIndexerRSS(ctx context.Context, indexerID string) error {
	_, err := app.schedules().RunNowPriority(ctx, RSSScheduleKey(indexerID), schedule.PriorityHigh)
	if ent.IsNotFound(err) {
		return nil
	}
	return err
}

func publishIndexerChange(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, id, action string) error {
	if err := audit.Record(identity.AuditRecord{Action: "indexer." + action, TargetType: "indexer", TargetID: id, Outcome: auditevent.OutcomeOk}); err != nil {
		return err
	}
	return tx.Publish(ctx, "health", "indexer.changed", map[string]string{"id": id, "action": action})
}

func valueOr[T any](value *T, fallback T) T {
	if value == nil {
		return fallback
	}
	return *value
}

// checkIndexerDefinition requires a valid stored body for a Cardigann
// indexer's definition id when it is saved.
func checkIndexerDefinition(ctx context.Context, catalog *ent.Client, row *ent.Indexer, creating bool) error {
	if row.Driver != indexer.DriverCardigann {
		return nil
	}
	resolved, err := definitions.ResolveFor(ctx, catalog, row.DefinitionID, row.DefinitionPin)
	if errors.Is(err, definitions.ErrDefinitionNotFound) && row.DefinitionPin != "" {
		return problem(400, "validation_failed", "No stored body of that definition has the pinned digest.")
	}
	if errors.Is(err, definitions.ErrDefinitionNotFound) {
		return problem(400, "validation_failed", "No valid Cardigann definition has that id. Refresh the definition feed first.")
	}
	if err != nil {
		return err
	}
	def, err := engine.Parse(row.DefinitionID+".yml", resolved.Body)
	if err != nil {
		return problem(400, "validation_failed", "That Cardigann definition cannot run.")
	}
	if creating {
		if reason := def.UnsupportedReason(); reason != "" {
			return problem(422, "validation_failed", "This tracker "+reason+".")
		}
	}
	known := map[string]bool{}
	for _, s := range def.Settings {
		known[s.Name] = true
	}
	for name := range row.Settings {
		if !known[name] {
			return problem(400, "validation_failed", "The definition has no setting named "+strconv.Quote(name)+".")
		}
	}
	base, err := url.Parse(row.BaseURL)
	if err == nil {
		if err := def.ValidateSearchSettings(base, row.Settings); err != nil {
			return problem(422, "validation_failed", err.Error())
		}
	}
	return nil
}

// definitionSHA is the digest of the body a Cardigann indexer runs.
func definitionSHA(ctx context.Context, catalog *ent.Client, row *ent.Indexer) (string, error) {
	if row.Driver != indexer.DriverCardigann {
		return "", nil
	}
	resolved, err := definitions.ResolveFor(ctx, catalog, row.DefinitionID, row.DefinitionPin)
	return resolved.SHA256, err
}

// checkIndexerIRCDefinition requires a set IRC definition to resolve from
// the autobrr feed (ACQ-137).
func (app *Service) checkIndexerIRCDefinition(ctx context.Context, catalog *ent.Client, row *ent.Indexer) error {
	if row.IrcDefinitionID == "" {
		return nil
	}
	if _, _, err := IRCDefinitionByID(ctx, catalog, row.IrcDefinitionID); err != nil {
		return problem(422, "validation_failed", "Choose an available IRC definition.")
	}
	return nil
}

type IndexerCapsArgs struct {
	ID      string `json:"indexerId"`
	Version int    `json:"version"`
}

func (IndexerCapsArgs) Kind() string { return "indexer_caps" }

type IndexerRSSArgs struct {
	ID string `json:"indexerId" river:"unique"`
}

func (IndexerRSSArgs) Kind() string { return "indexer_rss" }

const rssJitterPct = 20
const ircRSSMultiplier = 4

func RSSScheduleKey(indexerID string) string { return "rss:indexer:" + indexerID }

func RSSSchedule(row *ent.Indexer, ircOK bool) schedule.Def {
	minutes := row.RssIntervalMinutes
	if ircOK {
		minutes *= ircRSSMultiplier
	}
	return schedule.Def{
		Key: RSSScheduleKey(row.ID), Kind: IndexerRSSArgs{}.Kind(), Args: IndexerRSSArgs{ID: row.ID},
		SpecKind: schedule.Interval, Spec: fmt.Sprintf("%dm", minutes), JitterPct: rssJitterPct,
		Overlap: schedule.Skip, OwnerType: "indexer", OwnerID: row.ID,
	}
}

type IndexerInput struct {
	Name, BaseURL, APIKey                                           *string
	Driver                                                          *indexer.Driver
	Priority, RssIntervalMinutes                                    *int
	EnableInteractiveSearch, EnableAutoSearch, EnableRss, EnableIrc *bool
	MovieCategories, TVCategories                                   *[]int
	TorrentPolicy                                                   **model.TorrentPolicy
	DownloadClientHint                                              **string
	Tags                                                            *[]string
	Limits                                                          *acquisition.Limits
	SearchParameters                                                map[string][]string
	DefinitionID, DefinitionPin, IrcDefinitionID                    *string
	Settings, IrcSettings                                           *map[string]string
}

type IndexerPosition struct {
	Priority int
	ID       string
}

func (app *Service) CountIndexers(ctx context.Context) (int, error) {
	return app.store.Catalog.Indexer.Query().Count(ctx)
}

func (app *Service) ListIndexers(ctx context.Context, position *IndexerPosition, limit int) ([]*ent.Indexer, error) {
	query := app.store.Catalog.Indexer.Query()
	if position != nil {
		query.Where(indexer.Or(indexer.PriorityGT(position.Priority),
			indexer.And(indexer.PriorityEQ(position.Priority), indexer.IDGT(position.ID))))
	}
	return query.Order(ent.Asc(indexer.FieldPriority, indexer.FieldID)).WithState().Limit(limit).All(ctx)
}

func versionTag(version int) string { return strconv.Quote(strconv.Itoa(version)) }
