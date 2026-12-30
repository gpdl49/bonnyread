package api

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native/drivers"

	"context"
	"encoding/base64"
	"errors"
	"fmt"
	stdmaps "maps"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func ListManagedIndexers(ctx context.Context, service *managed.Service, params gen.ListIndexersParams) (gen.IndexerList, error) {
	result := gen.IndexerList{Items: []gen.Indexer{}, NextCursor: nullable.NewNullNullable[string]()}
	parseCursor := func() (*managed.IndexerPosition, error) {
		if params.Cursor == nil {
			return nil, nil
		}
		raw, err := base64.RawURLEncoding.DecodeString(string(*params.Cursor))
		scope, position, _ := strings.Cut(string(raw), ":")
		priority, id, _ := strings.Cut(position, ":")
		rank, rankErr := strconv.Atoi(priority)
		_, idErr := uuid.Parse(id)
		if err != nil || scope != "indexers" || rankErr != nil || rank < 1 || rank > 50 || idErr != nil {
			return nil, &Problem{Status: 400, Code: "cursor_mismatch", Detail: "Cursor does not match the indexer list."}
		}
		return &managed.IndexerPosition{Priority: rank, ID: id}, nil
	}
	if params.Include != nil {
		count, err := service.CountIndexers(ctx)
		if err != nil {
			return result, err
		}
		result.TotalCount = &count
	}
	position, err := parseCursor()
	if err != nil {
		return result, err
	}
	limit := valueOr(params.Limit, 50)
	rows, err := service.ListIndexers(ctx, position, limit+1)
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

func ManagedIndexerResponse(row *ent.Indexer, err error) (gen.Indexer, string, error) {
	if err != nil {
		return gen.Indexer{}, "", ManagedProblem(err)
	}
	return indexerResource(row), managed.IndexerETag(row), nil
}

func indexerResource(row *ent.Indexer) gen.Indexer {
	protocol := gen.IndexerProtocol("usenet")
	if managed.IndexerProtocol(row) == model.ProtocolTorrent {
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
	tvCategories := acquisition.TVCategories(row)
	result.TvCategories = &tvCategories
	if policy := acquisition.SeedPolicy(row); policy != nil {
		result.TorrentPolicy = nullable.NewNullableWithValue(gen.IndexerTorrentPolicy{
			MinSeeders: policy.MinSeeders, SeedRatio: policy.SeedRatio,
			SeedSeconds: policy.SeedSeconds, PackSeedSeconds: policy.PackSeedSeconds,
			PreferMagnet: policy.PreferMagnet, RejectBlockedExtensions: policy.RejectBlockedExt,
		})
	}
	if hint := acquisition.ClientHint(row); hint != "" {
		result.DownloadClientHint = nullable.NewNullableWithValue(hint)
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
		if values, ok := row.SearchParameters["tv"]; ok {
			items := make([]gen.IndexerSearchParametersTv, 0, len(values))
			for _, value := range values {
				items = append(items, gen.IndexerSearchParametersTv(value))
			}
			params.Tv = &items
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
	if input.Tv != nil {
		out["tv"] = []string{}
		for _, value := range *input.Tv {
			out["tv"] = append(out["tv"], string(value))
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

func valueOr[T any](value *T, fallback T) T {
	if value == nil {
		return fallback
	}
	return *value
}

func NativeIndexerDrivers() []gen.NativeIndexerDriver {
	result := []gen.NativeIndexerDriver{}
	for _, d := range drivers.All() {
		item := gen.NativeIndexerDriver{Id: d.ID, Name: d.Name, BaseUrl: d.BaseURL, Protocol: "torrent",
			Supersedes: append([]string{}, d.Supersedes...), Assumptions: append([]string{}, d.Assumptions...),
			RequestDelaySeconds: float32(d.Delay().Seconds()), Settings: []gen.NativeIndexerSetting{}}
		for _, s := range d.Settings {
			setting := gen.NativeIndexerSetting{Name: s.Name, Label: s.Label, Secret: s.Secret, Required: s.Required}
			if s.Help != "" {
				help := s.Help
				setting.Help = &help
			}
			item.Settings = append(item.Settings, setting)
		}
		result = append(result, item)
	}
	return result
}

func ManagedProblem(err error) error {
	var failure *managed.Error
	var mismatch *managed.IndexerPrecondition
	var limited *managed.IndexerTestLimited
	switch {
	case errors.As(err, &mismatch):
		return &IndexerPrecondition{ETag: mismatch.ETag}
	case errors.As(err, &limited):
		return &IndexerTestLimited{RetryAt: limited.RetryAt}
	case errors.As(err, &failure):
		return &Problem{Status: failure.Status, Code: failure.Code, Detail: failure.Detail}
	}
	return err
}

func ManagedIndexerCreate(in gen.IndexerCreate) managed.IndexerInput {
	return ManagedIndexerUpdate(gen.IndexerUpdate{
		Name: &in.Name, BaseUrl: &in.BaseUrl, Driver: &in.Driver, ApiKey: in.ApiKey,
		Priority: in.Priority, EnableInteractiveSearch: in.EnableInteractiveSearch, EnableAutoSearch: in.EnableAutoSearch,
		EnableRss: in.EnableRss, MovieCategories: in.MovieCategories, TvCategories: in.TvCategories, Tags: in.Tags, RssIntervalMinutes: in.RssIntervalMinutes,
		SearchParameters: in.SearchParameters, Limits: in.Limits, DefinitionId: in.DefinitionId,
		TorrentPolicy: in.TorrentPolicy, DownloadClientHint: in.DownloadClientHint,
		Settings: in.Settings, DefinitionPin: in.DefinitionPin, IrcDefinitionId: in.IrcDefinitionId,
		EnableIrc: in.EnableIrc, IrcSettings: in.IrcSettings,
	})
}

func ManagedIndexerUpdate(in gen.IndexerUpdate) managed.IndexerInput {
	input := managed.IndexerInput{
		Name: in.Name, BaseURL: in.BaseUrl, Priority: in.Priority, EnableInteractiveSearch: in.EnableInteractiveSearch,
		EnableAutoSearch: in.EnableAutoSearch, EnableRss: in.EnableRss, MovieCategories: in.MovieCategories, TVCategories: in.TvCategories,
		Tags: in.Tags, RssIntervalMinutes: in.RssIntervalMinutes, DefinitionID: in.DefinitionId,
		Settings: in.Settings, DefinitionPin: in.DefinitionPin, IrcDefinitionID: in.IrcDefinitionId,
		EnableIrc: in.EnableIrc, IrcSettings: in.IrcSettings,
	}
	if in.TorrentPolicy.IsSpecified() {
		var configured *model.TorrentPolicy
		if policy, err := in.TorrentPolicy.Get(); err == nil {
			configured = &model.TorrentPolicy{
				MinSeeders: policy.MinSeeders, SeedRatio: policy.SeedRatio,
				SeedSeconds: policy.SeedSeconds, PackSeedSeconds: policy.PackSeedSeconds,
				PreferMagnet: policy.PreferMagnet, RejectBlockedExt: policy.RejectBlockedExtensions,
			}
		}
		input.TorrentPolicy = &configured
	}
	if in.DownloadClientHint.IsSpecified() {
		var configured *string
		if hint, err := in.DownloadClientHint.Get(); err == nil {
			configured = &hint
		}
		input.DownloadClientHint = &configured
	}

	if in.Driver != nil {
		driver := indexer.Driver(*in.Driver)
		input.Driver = &driver
	}
	if in.ApiKey.IsSpecified() {
		value, _ := in.ApiKey.Get()
		input.APIKey = &value
	}
	if in.SearchParameters != nil {
		input.SearchParameters = indexerOverrides(in.SearchParameters)
	}
	if in.Limits != nil {
		limits := indexerLimits(in.Limits, acquisition.Limits{})
		input.Limits = &limits
	}
	return input
}
