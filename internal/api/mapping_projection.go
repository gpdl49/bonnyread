package api

import (
	"encoding/json"
	"errors"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/mappings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/animeidmap"
)

func MappingDatasetBody(view mappings.DatasetView) gen.MappingDataset {
	row := view.Row
	if row == nil {
		return gen.MappingDataset{}
	}
	out := gen.MappingDataset{
		Id: row.ID, Format: gen.MappingDatasetFormat(row.Format), RepoUrl: row.RepoURL, Path: row.Path, Ref: row.Ref,
		Enabled: row.Enabled, Follow: row.Follow, PinnedCommit: row.PinnedCommit, PinnedSha256: row.PinnedSha256,
		RefreshIntervalMinutes: row.RefreshIntervalMin, Commit: row.Commit, Blob: row.Blob, Sha256: row.Sha256,
		Records: row.Records, DailySeries: len(row.Daily), FetchedAt: row.FetchedAt, CheckedAt: row.CheckedAt,
		LastError: row.LastError, Stale: view.Stale, Version: row.Version,
	}
	if url := view.ContributionURL; url != "" {
		out.ContributionUrl = &url
	}
	return out
}

func SceneMappingBody(view mappings.SceneView) gen.SceneMapping {
	row := view.Row
	if row == nil {
		return gen.SceneMapping{}
	}
	out := gen.SceneMapping{Id: row.ID, TvdbId: row.TvdbID, Title: row.Title, ParseTerm: row.ParseTerm,
		SearchTerm: row.SearchTerm, Season: row.Season, SceneSeason: row.SceneSeason, FilterRegex: row.FilterRegex,
		Origin: gen.SceneMappingOrigin(row.Origin), DatasetId: row.DatasetID}
	if row.SearchMode != nil {
		mode := gen.SceneMappingSearchMode(*row.SearchMode)
		out.SearchMode = &mode
	}
	if url := view.ContributionURL; url != "" {
		record, _ := json.Marshal(mappings.Record(row))
		text := string(record)
		out.ContributionUrl, out.ContributionRecord = &url, &text
	}
	return out
}

func AnimeIDsBody(rows []*ent.AnimeIDMap) []gen.AnimeIdMapping {
	out := make([]gen.AnimeIdMapping, 0, len(rows))
	for _, row := range rows {
		item := gen.AnimeIdMapping{DatasetId: row.DatasetID, TvdbId: row.TvdbID, TvdbSeason: row.TvdbSeason,
			EpisodeOffset: row.EpisodeOffset, AnidbId: row.AnidbID, MalId: row.MalID, AnilistId: row.AnilistID, TmdbId: row.TmdbID}
		if row.TmdbKind != nil {
			kind := gen.AnimeIdMappingTmdbKindMovie
			if *row.TmdbKind == animeidmap.TmdbKindTv {
				kind = gen.AnimeIdMappingTmdbKindShow
			}
			item.TmdbKind = &kind
		}
		out = append(out, item)
	}
	return out
}

func SceneMappingInput(input gen.SceneMappingCreate) mappings.SceneRecord {
	record := mappings.SceneRecord{TVDBID: input.TvdbId, Title: input.Title, ParseTerm: valueOf(input.ParseTerm),
		SearchTerm: valueOf(input.SearchTerm), Season: input.Season, SceneSeason: input.SceneSeason, FilterRegex: valueOf(input.FilterRegex)}
	if input.SearchMode != nil {
		record.SearchMode = string(*input.SearchMode)
	}
	return record
}

func MappingDatasetProblem(err error) error {
	switch {
	case errors.Is(err, mappings.ErrNotFound):
		return &Problem{Status: 404, Code: "not_found", Detail: "Mapping dataset not found."}
	case errors.Is(err, mappings.ErrVersion):
		return &Problem{Status: 412, Code: "precondition_failed", Detail: "The mapping dataset changed. Reload and try again."}
	case errors.Is(err, mappings.ErrDatasetSettings):
		return &Problem{Status: 409, Code: "conflict", Detail: "Enable the mapping dataset and set its repository before refreshing it."}
	case errors.Is(err, mappings.ErrSceneNotFound):
		return &Problem{Status: 404, Code: "not_found", Detail: "Scene mapping not found."}
	case errors.Is(err, mappings.ErrNotLocal):
		return &Problem{Status: 409, Code: "conflict", Detail: "Dataset mappings cannot be removed; add a local mapping or disable the dataset."}
	case errors.Is(err, mappings.ErrInvalid):
		return &Problem{Status: 422, Code: "validation_failed", Detail: "Enter a TVDB id and a title with letters or digits."}
	case errors.Is(err, mappings.ErrAnimeLookup):
		return &Problem{Status: 422, Code: "validation_failed", Detail: "Enter a TVDB id."}
	}
	if invalid, ok := errors.AsType[mappings.DatasetValidationError](err); ok {
		var detail string
		switch invalid {
		case mappings.InvalidRepository:
			detail = "Enter a GitHub repository URL like https://github.com/owner/repo."
		case mappings.InvalidPath:
			detail = "Enter the dataset file's path in the repository."
		case mappings.InvalidCommit:
			detail = "Enter a full lowercase commit hash."
		case mappings.InvalidSHA256:
			detail = "Enter a lowercase hex sha256."
		case mappings.PinRequired:
			detail = "Pin a commit before turning following off."
		case mappings.InvalidInterval:
			detail = "The refresh interval is at least 60 minutes."
		}
		if detail != "" {
			return &Problem{Status: 422, Code: "validation_failed", Detail: detail}
		}
	}
	return err
}
