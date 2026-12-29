package app

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	stdmaps "maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexerstate"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/definitions"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/engine"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersession"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

var _ httpapi.IndexerBackend = (*App)(nil)

func (app *App) ListIndexers(ctx context.Context, params gen.ListIndexersParams) (gen.IndexerList, error) {
	result := gen.IndexerList{Items: []gen.Indexer{}, NextCursor: nullable.NewNullNullable[string]()}
	query := app.store.Catalog.Indexer.Query()
	if params.Include != nil {
		total, err := query.Count(ctx)
		if err != nil {
			return result, err
		}
		result.TotalCount = &total
	}
	if params.Cursor != nil {
		raw, err := base64.RawURLEncoding.DecodeString(string(*params.Cursor))
		scope, position, _ := strings.Cut(string(raw), ":")
		priority, id, _ := strings.Cut(position, ":")
		rank, rankErr := strconv.Atoi(priority)
		_, idErr := uuid.Parse(id)
		if err != nil || scope != "indexers" || rankErr != nil || rank < 1 || rank > 50 || idErr != nil {
			return result, problem(400, "cursor_mismatch", "Cursor does not match the indexer list.")
		}
		query.Where(indexer.Or(indexer.PriorityGT(rank), indexer.And(indexer.PriorityEQ(rank), indexer.IDGT(id))))
	}
	limit := valueOr(params.Limit, 50)
	rows, err := query.Order(ent.Asc(indexer.FieldPriority, indexer.FieldID)).WithState().Limit(limit + 1).All(ctx)
	if err != nil {
		return result, err
	}
	if len(rows) > limit {
		last := rows[limit-1]
		cursor := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "indexers:%d:%s", last.Priority, last.ID))
		result.NextCursor.Set(cursor)
		rows = rows[:limit]
	}
	for _, row := range rows {
		result.Items = append(result.Items, indexerResource(row))
	}
	return result, nil
}

func readIndexer(ctx context.Context, catalog *ent.Client, id string) (*ent.Indexer, error) {
	row, err := catalog.Indexer.Query().Where(indexer.IDEQ(id)).WithState().Only(ctx)
	return row, notFound(err, "Indexer not found.")
}

func (app *App) GetIndexer(ctx context.Context, id string) (gen.Indexer, string, error) {
	row, err := readIndexer(ctx, app.store.Catalog, id)
	return indexerResponse(row, err)
}

func (app *App) CreateIndexer(ctx context.Context, input gen.IndexerCreate) (gen.Indexer, string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return indexerResponse(nil, err)
	}
	row := &ent.Indexer{
		ID: id.String(), Name: input.Name, BaseURL: input.BaseUrl, Driver: indexer.Driver(input.Driver),
		Priority: valueOr(input.Priority, 25), EnableInteractiveSearch: valueOr(input.EnableInteractiveSearch, true),
		EnableAutoSearch: valueOr(input.EnableAutoSearch, true), EnableRss: valueOr(input.EnableRss, false),
		MovieCategories: valueOr(input.MovieCategories, []int{2000}), Tags: valueOr(input.Tags, []string{}),
		RssIntervalMinutes: valueOr(input.RssIntervalMinutes, 15), SearchParameters: indexerOverrides(input.SearchParameters),
		Limits: indexerLimits(input.Limits, acquisition.Limits{QueryWindow: "day", GrabWindow: "day", MinIntervalSeconds: 1}),
	}
	row.APIKey, _ = input.ApiKey.Get()
	row.DefinitionID = valueOr(input.DefinitionId, "")
	row.Settings = valueOr(input.Settings, map[string]string{})
	row.DefinitionPin = valueOr(input.DefinitionPin, "")
	row.IrcDefinitionID = valueOr(input.IrcDefinitionId, "")
	row.EnableIrc = valueOr(input.EnableIrc, false)
	row.IrcSettings = valueOr(input.IrcSettings, map[string]string{})
	if err := validateIndexer(row); err != nil {
		return indexerResponse(nil, err)
	}
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if err := tx.Catalog.Indexer.Create().SetID(row.ID).SetName(row.Name).SetBaseURL(row.BaseURL).SetDriver(row.Driver).
			SetAPIKey(row.APIKey).SetPriority(row.Priority).SetEnableInteractiveSearch(row.EnableInteractiveSearch).
			SetEnableAutoSearch(row.EnableAutoSearch).SetEnableRss(row.EnableRss).SetMovieCategories(row.MovieCategories).
			SetTags(row.Tags).SetRssIntervalMinutes(row.RssIntervalMinutes).SetSearchParameters(row.SearchParameters).
			SetLimits(row.Limits).SetDefinitionID(row.DefinitionID).SetSettings(row.Settings).SetDefinitionPin(row.DefinitionPin).
			SetIrcDefinitionID(row.IrcDefinitionID).SetEnableIrc(row.EnableIrc).SetIrcSettings(row.IrcSettings).Exec(ctx); err != nil {
			return err
		}
		if err := checkIndexerDefinition(ctx, tx.Catalog, row); err != nil {
			return err
		}
		if err := checkIndexerIRCDefinition(ctx, tx.Catalog, row); err != nil {
			return err
		}
		used, err := definitionSHA(ctx, tx.Catalog, row)
		if err != nil {
			return err
		}
		if err := tx.Catalog.IndexerState.Create().SetIndexerID(row.ID).SetDefinitionUsed(used).Exec(ctx); err != nil {
			return err
		}
		if err := app.syncIndexerSchedule(ctx, tx, row); err != nil {
			return err
		}
		return publishIndexerChange(ctx, tx, audit, row.ID, "created")
	})
	if err != nil {
		return indexerResponse(nil, err)
	}
	app.wakeIRC()
	return app.GetIndexer(ctx, row.ID)
}

func (app *App) UpdateIndexer(ctx context.Context, id, tag string, input gen.IndexerUpdate) (gen.Indexer, string, error) {
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := readIndexer(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if err := checkIndexerTag(row, tag); err != nil {
			return err
		}
		row.Name = valueOr(input.Name, row.Name)
		row.BaseURL = valueOr(input.BaseUrl, row.BaseURL)
		row.Driver = indexer.Driver(valueOr(input.Driver, gen.IndexerDriver(row.Driver)))
		row.Priority = valueOr(input.Priority, row.Priority)
		row.EnableInteractiveSearch = valueOr(input.EnableInteractiveSearch, row.EnableInteractiveSearch)
		row.EnableAutoSearch = valueOr(input.EnableAutoSearch, row.EnableAutoSearch)
		row.EnableRss = valueOr(input.EnableRss, row.EnableRss)
		row.MovieCategories = valueOr(input.MovieCategories, row.MovieCategories)
		row.Tags = valueOr(input.Tags, row.Tags)
		row.RssIntervalMinutes = valueOr(input.RssIntervalMinutes, row.RssIntervalMinutes)
		row.Limits = indexerLimits(input.Limits, row.Limits)
		if input.SearchParameters != nil {
			row.SearchParameters = indexerOverrides(input.SearchParameters)
		}
		if input.ApiKey.IsSpecified() {
			row.APIKey, _ = input.ApiKey.Get()
		}
		// A pin names a body of one definition, so choosing another clears it.
		if input.DefinitionId != nil && *input.DefinitionId != row.DefinitionID {
			row.DefinitionPin = ""
		}
		row.DefinitionID = valueOr(input.DefinitionId, row.DefinitionID)
		row.DefinitionPin = valueOr(input.DefinitionPin, row.DefinitionPin)
		if input.Settings != nil {
			row.Settings = *input.Settings
		}
		row.IrcDefinitionID = valueOr(input.IrcDefinitionId, row.IrcDefinitionID)
		row.EnableIrc = valueOr(input.EnableIrc, row.EnableIrc)
		if input.IrcSettings != nil {
			row.IrcSettings = *input.IrcSettings
		}
		if err := validateIndexer(row); err != nil {
			return err
		}
		if err := checkIndexerDefinition(ctx, tx.Catalog, row); err != nil {
			return err
		}
		if err := checkIndexerIRCDefinition(ctx, tx.Catalog, row); err != nil {
			return err
		}
		if err := row.Update().SetName(row.Name).SetBaseURL(row.BaseURL).SetDriver(row.Driver).SetAPIKey(row.APIKey).
			SetPriority(row.Priority).SetEnableInteractiveSearch(row.EnableInteractiveSearch).SetEnableAutoSearch(row.EnableAutoSearch).
			SetEnableRss(row.EnableRss).SetMovieCategories(row.MovieCategories).SetTags(row.Tags).
			SetRssIntervalMinutes(row.RssIntervalMinutes).SetSearchParameters(row.SearchParameters).SetLimits(row.Limits).
			SetDefinitionID(row.DefinitionID).SetSettings(row.Settings).SetDefinitionPin(row.DefinitionPin).
			SetIrcDefinitionID(row.IrcDefinitionID).SetEnableIrc(row.EnableIrc).SetIrcSettings(row.IrcSettings).AddVersion(1).Exec(ctx); err != nil {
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
		if err := app.syncIndexerSchedule(ctx, tx, row); err != nil {
			return err
		}
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, indexerCapsArgs{ID: id, Version: row.Version + 1}, nil); err != nil {
			return err
		}
		return publishIndexerChange(ctx, tx, audit, id, "updated")
	})
	if err != nil {
		return indexerResponse(nil, err)
	}
	app.wakeIRC()
	return app.GetIndexer(ctx, id)
}

func (app *App) DeleteIndexer(ctx context.Context, id, tag string) error {
	defer app.wakeIRC()
	if err := app.deleteIndexer(ctx, id, tag); err != nil {
		return err
	}
	// The indexer's spacing, budgets and cooldown go with it.
	if err := app.rateLimiter().DeleteKey(context.WithoutCancel(ctx), indexerRateKey(id)); err != nil {
		slog.WarnContext(ctx, "Could not delete the rate key of a deleted indexer", "indexer", id, "error", err)
	}
	return nil
}

func (app *App) deleteIndexer(ctx context.Context, id, tag string) error {
	return app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := readIndexer(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if err := checkIndexerTag(row, tag); err != nil {
			return err
		}
		if _, err := tx.Catalog.IndexerSession.Delete().Where(indexersession.IndexerIDEQ(id)).Exec(ctx); err != nil {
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

func (app *App) TestIndexer(ctx context.Context, id string) (gen.Indexer, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	row, err := readIndexer(ctx, app.store.Catalog, id)
	if err != nil {
		return indexerResponse(nil, err)
	}
	_, err = app.indexerCaps(ctx, row, "interactive", true)
	if err != nil {
		var provider *acquisition.RequestError
		switch {
		case errors.Is(err, errIndexerChanged):
			err = problem(409, "conflict", "The indexer changed during the test.")
		case errors.As(err, &provider) && provider.Class == "auth":
			err = problem(422, "upstream_auth_failed", "The indexer rejected its credentials.")
		case errors.As(err, &provider) && (provider.Class == "rate_limited" || provider.Class == "budget_denied" || provider.Class == "spacing"):
			err = &httpapi.IndexerTestLimited{RetryAt: provider.RetryAt}
		default:
			err = problem(503, "provider_unavailable", "Could not read indexer capabilities.")
		}
		return indexerResponse(nil, err)
	}
	if row.Driver == indexer.DriverCardigann {
		// Cardigann capabilities come from the definition, so the test logs
		// in to check the credentials (ACQ-121, ACQ-122).
		if err := app.testCardigannLogin(ctx, row); err != nil {
			return indexerResponse(nil, err)
		}
	}
	if row.Driver == indexer.DriverNative {
		if err := app.testNativeIndexer(ctx, row); err != nil {
			return indexerResponse(nil, err)
		}
	}
	if row.Driver == indexer.DriverRss {
		if err := app.testRSSIndexer(ctx, row); err != nil {
			return indexerResponse(nil, err)
		}
	}
	return app.GetIndexer(ctx, id)
}

func indexerResponse(row *ent.Indexer, err error) (gen.Indexer, string, error) {
	if err != nil {
		return gen.Indexer{}, "", err
	}
	return indexerResource(row), indexerETag(row), nil
}

func indexerResource(row *ent.Indexer) gen.Indexer {
	protocol := gen.IndexerProtocol("usenet")
	if indexerProtocol(row) == model.ProtocolTorrent {
		protocol = "torrent"
	}
	result := gen.Indexer{
		Id: uuid.MustParse(row.ID), Name: row.Name, Driver: gen.IndexerDriver(row.Driver), Protocol: protocol,
		BaseUrl: row.BaseURL, ApiKeySet: row.APIKey != "", EnableInteractiveSearch: row.EnableInteractiveSearch,
		EnableAutoSearch: row.EnableAutoSearch, EnableRss: row.EnableRss, Priority: row.Priority,
		MovieCategories: row.MovieCategories, Tags: row.Tags, RssIntervalMinutes: row.RssIntervalMinutes, Version: row.Version,
		Limits: gen.IndexerLimits{QueryLimit: row.Limits.QueryLimit, QueryWindow: gen.IndexerLimitsQueryWindow(row.Limits.QueryWindow),
			GrabLimit: row.Limits.GrabLimit, GrabWindow: gen.IndexerLimitsGrabWindow(row.Limits.GrabWindow),
			MinIntervalSeconds: row.Limits.MinIntervalSeconds},
	}
	if row.Driver == indexer.DriverRss {
		settings := slices.Sorted(stdmaps.Keys(row.Settings))
		result.SettingsSet = &settings
	}
	if row.Driver == indexer.DriverCardigann || row.Driver == indexer.DriverNative {
		definitionID := row.DefinitionID
		settings := make([]string, 0, len(row.Settings))
		for name := range row.Settings {
			settings = append(settings, name)
		}
		slices.Sort(settings)
		result.DefinitionId, result.SettingsSet = &definitionID, &settings
		if pin := row.DefinitionPin; pin != "" {
			result.DefinitionPin = &pin
		}
		if state := row.Edges.State; state != nil && state.DefinitionUsed != "" {
			result.DefinitionUsed = &state.DefinitionUsed
		}
	}
	if row.IrcDefinitionID != "" || row.EnableIrc || len(row.IrcSettings) > 0 {
		definitionID, enabled := row.IrcDefinitionID, row.EnableIrc
		names := slices.Sorted(stdmaps.Keys(row.IrcSettings))
		result.IrcDefinitionId, result.EnableIrc, result.IrcSettingsSet = &definitionID, &enabled, &names
	}
	if state := row.Edges.State; state != nil {
		if facet, ok := state.Facets["irc"]; ok {
			result.IrcFacet = apiFacet(facet)
		}
	}
	if len(row.SearchParameters) > 0 {
		params := gen.IndexerSearchParameters{}
		if values, ok := row.SearchParameters["movie"]; ok {
			items := make([]gen.IndexerSearchParametersMovie, 0, len(values))
			for _, value := range values {
				items = append(items, gen.IndexerSearchParametersMovie(value))
			}
			params.Movie = &items
		}
		if values, ok := row.SearchParameters["search"]; ok {
			items := make([]gen.IndexerSearchParametersSearch, 0, len(values))
			for _, value := range values {
				items = append(items, gen.IndexerSearchParametersSearch(value))
			}
			params.Search = &items
		}
		result.SearchParameters = &params
	}
	if state := row.Edges.State; state != nil && state.CapsFetchedAt != nil {
		result.CapsFetchedAt = state.CapsFetchedAt
		result.Capabilities = &gen.IndexerCapabilities{Categories: apiIndexerCategories(state.Caps.Categories),
			MaxPage: state.Caps.MaxPage, Modes: state.Caps.Modes}
	}
	return result
}

func apiIndexerCategories(values []acquisition.Category) []gen.IndexerCategory {
	result := make([]gen.IndexerCategory, 0, len(values))
	for _, value := range values {
		item := gen.IndexerCategory{Id: value.ID, Name: value.Name}
		if len(value.Children) > 0 {
			children := apiIndexerCategories(value.Children)
			item.Children = &children
		}
		result = append(result, item)
	}
	return result
}

func indexerETag(row *ent.Indexer) string {
	if state := row.Edges.State; state != nil && state.CapsFetchedAt != nil {
		return fmt.Sprintf("\"%d-%d\"", row.Version, state.CapsFetchedAt.UnixNano())
	}
	return httpapi.NamingETag(row.Version)
}

func checkIndexerTag(row *ent.Indexer, tag string) error {
	if tag == "" {
		return problem(428, "precondition_required", "Send the indexer ETag in If-Match.")
	}
	current := indexerETag(row)
	for match := range strings.SplitSeq(tag, ",") {
		if strings.TrimSpace(match) == current {
			return nil
		}
	}
	return &httpapi.IndexerPrecondition{ETag: current}
}

func validateIndexer(row *ent.Indexer) error {
	row.Name = strings.TrimSpace(row.Name)
	row.BaseURL = strings.TrimSpace(row.BaseURL)
	if row.Name == "" {
		return problem(400, "validation_failed", "Enter an indexer name.")
	}
	if !gen.IndexerDriver(row.Driver).Valid() {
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

func indexerLimits(input *gen.IndexerLimits, existing acquisition.Limits) acquisition.Limits {
	if input == nil {
		return existing
	}
	return acquisition.Limits{QueryLimit: input.QueryLimit, GrabLimit: input.GrabLimit,
		QueryWindow: string(input.QueryWindow), GrabWindow: string(input.GrabWindow), MinIntervalSeconds: input.MinIntervalSeconds}
}

func indexerOverrides(input *gen.IndexerSearchParameters) map[string][]string {
	out := map[string][]string{}
	if input == nil {
		return out
	}
	if input.Movie != nil {
		out["movie"] = []string{}
		for _, value := range *input.Movie {
			out["movie"] = append(out["movie"], string(value))
		}
	}
	if input.Search != nil {
		out["search"] = []string{}
		for _, value := range *input.Search {
			out["search"] = append(out["search"], string(value))
		}
	}
	return out
}

// syncIndexerSchedule keeps the indexer's RSS schedule in step with it, in
// the same transaction (PLT-046).
func (app *App) syncIndexerSchedule(ctx context.Context, tx *store.Tx, row *ent.Indexer) error {
	if !row.EnableRss {
		return app.schedules().Delete(ctx, tx, rssScheduleKey(row.ID))
	}
	state, err := tx.Catalog.IndexerState.Query().Where(indexerstate.IndexerIDEQ(row.ID)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return err
	}
	return app.schedules().Put(ctx, tx, rssSchedule(row, state != nil && indexerIRCOK(state)))
}

// indexerIRCFacet is the facet the IRC announce listener keeps (ACQ-095).
const indexerIRCFacet = "irc"

func indexerIRCOK(state *ent.IndexerState) bool {
	return state.Facets[indexerIRCFacet].State == "ok"
}

// SetIndexerIRCHealth records whether the indexer's IRC facet is ok and
// stretches or restores its RSS interval to match (×4 while ok). When the
// facet leaves ok, an RSS catch-up poll is enqueued at high priority
// (ACQ-095). It is the hook for the IRC announce listener.
func (app *App) SetIndexerIRCHealth(ctx context.Context, indexerID string, ok bool) error {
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
		left = indexerIRCOK(state) && !ok
		facet := facets[indexerIRCFacet]
		if ok {
			facet.State, facet.LastSuccess = "ok", time.Now().UTC()
		} else {
			facet.State = "down"
		}
		facets[indexerIRCFacet] = facet
		if err := tx.Catalog.IndexerState.UpdateOneID(state.ID).SetFacets(facets).Exec(ctx); err != nil {
			return err
		}
		return app.syncIndexerSchedule(ctx, tx, row)
	})
	if err != nil || !left {
		return err
	}
	return app.CatchUpIndexerRSS(ctx, indexerID)
}

// CatchUpIndexerRSS enqueues an immediate RSS poll at high priority, for the
// IRC listener when announces may have been missed: the facet left ok or the
// network lease changed holder (ACQ-095). It does nothing when RSS is off.
func (app *App) CatchUpIndexerRSS(ctx context.Context, indexerID string) error {
	_, err := app.schedules().RunNowPriority(ctx, rssScheduleKey(indexerID), schedule.PriorityHigh)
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
func checkIndexerDefinition(ctx context.Context, catalog *ent.Client, row *ent.Indexer) error {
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
	known := map[string]bool{}
	for _, s := range def.Settings {
		known[s.Name] = true
	}
	for name := range row.Settings {
		if !known[name] {
			return problem(400, "validation_failed", "The definition has no setting named "+strconv.Quote(name)+".")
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
func checkIndexerIRCDefinition(ctx context.Context, catalog *ent.Client, row *ent.Indexer) error {
	if row.IrcDefinitionID == "" {
		return nil
	}
	if _, _, err := ircDefinition(ctx, catalog, row.IrcDefinitionID); err != nil {
		return problem(422, "validation_failed", "Choose an available IRC definition.")
	}
	return nil
}

func apiFacet(state acquisition.FacetState) *gen.IndexerFacet {
	facet := gen.IndexerFacet{State: state.State}
	if state.Class != "" {
		facet.Class = &state.Class
	}
	if !state.LastSuccess.IsZero() {
		facet.LastSuccess = &state.LastSuccess
	}
	if !state.FailingSince.IsZero() {
		facet.FailingSince = &state.FailingSince
	}
	return &facet
}
