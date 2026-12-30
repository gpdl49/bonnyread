package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/feed"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/mappings"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/animeidmap"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mappingdataset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/scenemapping"
)

// Mapping datasets (08-metadata MET-025 to MET-033) are fetched at runtime
// from GitHub, pinned by commit, verified against the Git blob ID and stored
// in the database. The legal review of MET-029 is still open; nothing is
// embedded or shipped.

var _ httpapi.MappingDatasetBackend = (*App)(nil)

// mappingUpdateArgs runs the update job of one dataset.
type mappingUpdateArgs struct {
	Dataset string `json:"dataset" river:"unique"`
}

func (mappingUpdateArgs) Kind() string { return "mapping_dataset_update" }

type mappingUpdateWorker struct {
	river.WorkerDefaults[mappingUpdateArgs]
	app *App
}

func (w *mappingUpdateWorker) Timeout(*river.Job[mappingUpdateArgs]) time.Duration {
	return 10 * time.Minute
}

func (w *mappingUpdateWorker) Work(ctx context.Context, job *river.Job[mappingUpdateArgs]) error {
	result, err := w.app.mappingUpdater().Update(ctx, job.Args.Dataset)
	switch {
	case errors.Is(err, mappings.ErrNotFound), errors.Is(err, mappings.ErrDisabled),
		errors.Is(err, mappings.ErrVersion), errors.Is(err, mappings.ErrNotConfigured):
		// Nothing to retry: a settings change queues its own job.
		return nil
	case err != nil:
		return err
	}
	if result.Changed {
		slog.InfoContext(ctx, "mapping dataset updated", "dataset", job.Args.Dataset, "commit", result.Commit,
			"records", result.Records, "skipped", result.Skipped)
	}
	return nil
}

// mappingsFollowArgs queues every due dataset and reprojects scene mappings,
// so series added since the last import gain their scene titles.
type mappingsFollowArgs struct{}

func (mappingsFollowArgs) Kind() string { return "mapping_datasets_follow" }

type mappingsFollowWorker struct {
	river.WorkerDefaults[mappingsFollowArgs]
	app *App
}

func (w *mappingsFollowWorker) Work(ctx context.Context, _ *river.Job[mappingsFollowArgs]) error {
	return w.app.store.Transact(ctx, func(tx *store.Tx) error {
		rows, err := tx.Catalog.MappingDataset.Query().All(ctx)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		for _, row := range rows {
			if !mappings.Due(row, now) {
				continue
			}
			if _, err := w.app.store.Queue.InsertTx(ctx, tx.SQL, mappingUpdateArgs{Dataset: row.ID},
				&river.InsertOpts{UniqueOpts: managed.IndexerPendingUnique()}); err != nil {
				return err
			}
		}
		return mappings.Project(ctx, tx.Catalog)
	})
}

// mappingsFollowSchedule is the system schedule of the follow check
// (PLT-046). A fresh install fetches within the hour. Each dataset's own interval (6 h by default, MET-028) decides
// whether the hourly tick fetches it.
var mappingsFollowSchedule = schedule.Def{
	Key: "system:mapping_datasets_follow", Kind: mappingsFollowArgs{}.Kind(),
	SpecKind: schedule.Cron, Spec: "40 * * * *", TZ: "UTC", Overlap: schedule.Skip,
}

func (app *App) addMappingWorkers(workers *river.Workers) {
	river.AddWorker(workers, &mappingUpdateWorker{app: app})
	river.AddWorker(workers, &mappingsFollowWorker{app: app})
}

// The GitHub origins are replaced by tests.
var (
	mappingRawOrigin = mappings.DefaultRawOrigin
	mappingAPIOrigin = feed.DefaultAPIOrigin
)

func (app *App) mappingUpdater() *mappings.Updater {
	return &mappings.Updater{Store: app.store, Fetcher: func(ctx context.Context) (mappings.Fetcher, error) {
		apiClient, err := app.mappingClient(ctx, "api.github.com", mappingAPIOrigin != feed.DefaultAPIOrigin, feed.MaxAPIBytes)
		if err != nil {
			return mappings.Fetcher{}, err
		}
		rawClient, err := app.mappingClient(ctx, "raw.githubusercontent.com", mappingRawOrigin != mappings.DefaultRawOrigin, mappings.MaxFileBytes+1)
		if err != nil {
			return mappings.Fetcher{}, err
		}
		return mappings.Fetcher{API: apiClient, Raw: rawClient, APIOrigin: mappingAPIOrigin, RawOrigin: mappingRawOrigin}, nil
	}}
}

// mappingClient follows the definition feeds' egress policy: the default
// proxy when one is configured, else a direct client restricted to public
// addresses.
func (app *App) mappingClient(ctx context.Context, host string, stubbed bool, maxBytes int64) (*httpx.Client, error) {
	proxy, _, err := settings.Proxy(ctx, app.store.Catalog, settings.Feeds(), nil)
	if err != nil {
		return nil, err
	}
	class := httpx.Untrusted
	if proxy != nil || stubbed {
		class = httpx.AdminConfigured
	}
	return httpx.New(httpx.Policy{
		Purpose: "mappings", Host: host, Class: class, Proxy: proxy,
		Timeout: 3 * time.Minute, MaxResponseBytes: maxBytes,
		UserAgent: "bonnyread (+https://github.com/gpdl49/bonnyread)",
	})
}

// projectSceneMappings projects mappings for one series after it is added.
// A failure is logged: the hourly follow job projects again.
func (app *App) projectSceneMappings(ctx context.Context, tvdbID int64) {
	err := app.store.Transact(ctx, func(tx *store.Tx) error { return mappings.Project(ctx, tx.Catalog, tvdbID) })
	if err != nil {
		slog.WarnContext(ctx, "scene mapping projection failed", "tvdb", tvdbID, "error", err)
	}
}

func mappingDatasetResource(row *ent.MappingDataset, now time.Time) gen.MappingDataset {
	out := gen.MappingDataset{
		Id: row.ID, Format: gen.MappingDatasetFormat(row.Format), RepoUrl: row.RepoURL, Path: row.Path, Ref: row.Ref,
		Enabled: row.Enabled, Follow: row.Follow, PinnedCommit: row.PinnedCommit, PinnedSha256: row.PinnedSha256,
		RefreshIntervalMinutes: row.RefreshIntervalMin, Commit: row.Commit, Blob: row.Blob, Sha256: row.Sha256,
		Records: row.Records, DailySeries: len(row.Daily), FetchedAt: row.FetchedAt, CheckedAt: row.CheckedAt,
		LastError: row.LastError, Stale: mappingStale(row, now), Version: row.Version,
	}
	if url := mappings.ContributionURL(row); url != "" && row.Format == mappingdataset.FormatSceneMappings {
		out.ContributionUrl = &url
	}
	return out
}

// mappingStale reports an enabled, configured dataset whose records were
// not confirmed for more than 7 days, or never fetched in 7 days since it
// was configured (MET-033).
func mappingStale(row *ent.MappingDataset, now time.Time) bool {
	if !row.Enabled || row.RepoURL == "" {
		return false
	}
	since := row.UpdatedAt
	if row.FetchedAt != nil {
		since = *row.FetchedAt
	}
	return now.Sub(since) > mappings.StaleAfter
}

func (app *App) ListMappingDatasets(ctx context.Context) ([]gen.MappingDataset, error) {
	rows, err := app.store.Catalog.MappingDataset.Query().Order(ent.Asc(mappingdataset.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	out := make([]gen.MappingDataset, 0, len(rows))
	for _, row := range rows {
		out = append(out, mappingDatasetResource(row, now))
	}
	return out, nil
}

func (app *App) UpdateMappingDataset(ctx context.Context, id, tag string, input gen.MappingDatasetUpdate) (out gen.MappingDataset, err error) {
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.MappingDataset.Get(ctx, id)
		if err != nil {
			return notFound(err, "Mapping dataset not found.")
		}
		if tag != httpapi.NamingETag(row.Version) {
			return problem(412, "precondition_failed", "The mapping dataset changed. Reload and try again.")
		}
		next := *row
		if input.Enabled != nil {
			next.Enabled = *input.Enabled
		}
		if input.Follow != nil {
			next.Follow = *input.Follow
		}
		if input.RepoUrl != nil {
			next.RepoURL = *input.RepoUrl
		}
		if input.Path != nil {
			next.Path = *input.Path
		}
		if input.Ref != nil {
			next.Ref = *input.Ref
		}
		if input.PinnedCommit != nil {
			next.PinnedCommit = *input.PinnedCommit
		}
		if input.PinnedSha256 != nil {
			next.PinnedSha256 = *input.PinnedSha256
		}
		if input.RefreshIntervalMinutes != nil {
			next.RefreshIntervalMin = *input.RefreshIntervalMinutes
		}
		switch {
		case next.RepoURL != "" && !mappings.ValidRepoURL(next.RepoURL):
			return problem(422, "validation_failed", "Enter a GitHub repository URL like https://github.com/owner/repo.")
		case !mappings.ValidPath(next.Path):
			return problem(422, "validation_failed", "Enter the dataset file's path in the repository.")
		case next.PinnedCommit != "" && !mappings.ValidCommit(next.PinnedCommit):
			return problem(422, "validation_failed", "Enter a full lowercase commit hash.")
		case next.PinnedSha256 != "" && !mappings.ValidSHA256(next.PinnedSha256):
			return problem(422, "validation_failed", "Enter a lowercase hex sha256.")
		case !next.Follow && next.PinnedCommit == "":
			return problem(422, "validation_failed", "Pin a commit before turning following off.")
		case next.RefreshIntervalMin < 60:
			return problem(422, "validation_failed", "The refresh interval is at least 60 minutes.")
		}
		saved, err := tx.Catalog.MappingDataset.UpdateOne(row).Where(mappingdataset.VersionEQ(row.Version)).
			SetEnabled(next.Enabled).SetFollow(next.Follow).SetRepoURL(next.RepoURL).SetPath(next.Path).SetRef(next.Ref).
			SetPinnedCommit(next.PinnedCommit).SetPinnedSha256(next.PinnedSha256).SetRefreshIntervalMin(next.RefreshIntervalMin).
			SetVersion(row.Version + 1).Save(ctx)
		if ent.IsNotFound(err) {
			return problem(412, "precondition_failed", "The mapping dataset changed. Reload and try again.")
		}
		if err != nil {
			return err
		}
		if saved.Enabled && saved.RepoURL != "" {
			if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, mappingUpdateArgs{Dataset: id}, nil); err != nil {
				return err
			}
		}
		// Enabling or disabling a scene dataset changes the projected titles.
		if saved.Format == mappingdataset.FormatSceneMappings && saved.Enabled != row.Enabled {
			if err := mappings.Project(ctx, tx.Catalog); err != nil {
				return err
			}
		}
		if err := tx.Publish(ctx, "health", "metadata.mappings_updated", map[string]any{
			"type": "metadata.mappings_updated", "dataset": id, "commit": ""}); err != nil {
			return err
		}
		out = mappingDatasetResource(saved, time.Now())
		return audit.Record(identity.AuditRecord{Action: "mapping_dataset.updated", Outcome: auditevent.OutcomeOk,
			TargetType: "mapping_dataset", TargetID: id})
	})
	return out, err
}

func (app *App) RefreshMappingDataset(ctx context.Context, id string) (out gen.MappingDataset, err error) {
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		row, err := tx.Catalog.MappingDataset.Get(ctx, id)
		if err != nil {
			return notFound(err, "Mapping dataset not found.")
		}
		if !row.Enabled || row.RepoURL == "" {
			return problem(409, "conflict", "Enable the mapping dataset and set its repository before refreshing it.")
		}
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, mappingUpdateArgs{Dataset: id},
			&river.InsertOpts{UniqueOpts: managed.IndexerPendingUnique()}); err != nil {
			return err
		}
		out = mappingDatasetResource(row, time.Now())
		return nil
	})
	return out, err
}

func sceneMappingResource(row *ent.SceneMapping, scene *ent.MappingDataset) gen.SceneMapping {
	out := gen.SceneMapping{Id: row.ID, TvdbId: row.TvdbID, Title: row.Title, ParseTerm: row.ParseTerm,
		SearchTerm: row.SearchTerm, Season: row.Season, SceneSeason: row.SceneSeason, FilterRegex: row.FilterRegex,
		Origin: gen.SceneMappingOrigin(row.Origin), DatasetId: row.DatasetID}
	if row.SearchMode != nil {
		mode := gen.SceneMappingSearchMode(*row.SearchMode)
		out.SearchMode = &mode
	}
	if row.Origin == scenemapping.OriginUser {
		if url := mappings.ContributionURL(scene); url != "" {
			record, _ := json.Marshal(mappings.Record(row))
			text := string(record)
			out.ContributionUrl, out.ContributionRecord = &url, &text
		}
	}
	return out
}

func (app *App) ListSceneMappings(ctx context.Context, tvdbID int64) ([]gen.SceneMapping, error) {
	catalog := app.store.Catalog
	rows, err := catalog.SceneMapping.Query().Where(scenemapping.TvdbIDEQ(tvdbID)).
		Order(ent.Asc(scenemapping.FieldOrigin), ent.Asc(scenemapping.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	scene, err := catalog.MappingDataset.Query().Where(mappingdataset.IDEQ(mappings.SceneDatasetID)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, err
	}
	out := make([]gen.SceneMapping, 0, len(rows))
	for _, origin := range []bool{true, false} { // local first
		for _, row := range rows {
			if (row.Origin == scenemapping.OriginUser) == origin {
				out = append(out, sceneMappingResource(row, scene))
			}
		}
	}
	return out, nil
}

func (app *App) CreateSceneMapping(ctx context.Context, input gen.SceneMappingCreate) (out gen.SceneMapping, err error) {
	record := mappings.SceneRecord{TVDBID: input.TvdbId, Title: input.Title, ParseTerm: valueOf(input.ParseTerm),
		SearchTerm: valueOf(input.SearchTerm), Season: input.Season, SceneSeason: input.SceneSeason, FilterRegex: valueOf(input.FilterRegex)}
	if input.SearchMode != nil {
		record.SearchMode = string(*input.SearchMode)
	}
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := mappings.CreateLocal(ctx, tx.Catalog, record)
		if errors.Is(err, mappings.ErrInvalid) {
			return problem(422, "validation_failed", "Enter a TVDB id and a title with letters or digits.")
		}
		if err != nil {
			return err
		}
		scene, err := tx.Catalog.MappingDataset.Query().Where(mappingdataset.IDEQ(mappings.SceneDatasetID)).Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		out = sceneMappingResource(row, scene)
		return audit.Record(identity.AuditRecord{Action: "scene_mapping.created", Outcome: auditevent.OutcomeOk,
			TargetType: "scene_mapping", TargetID: strconv.FormatInt(row.ID, 10)})
	})
	return out, err
}

func (app *App) DeleteSceneMapping(ctx context.Context, id int64) error {
	return app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		err := mappings.DeleteLocal(ctx, tx.Catalog, id)
		switch {
		case ent.IsNotFound(err):
			return notFound(err, "Scene mapping not found.")
		case errors.Is(err, mappings.ErrNotLocal):
			return problem(409, "conflict", "Dataset mappings cannot be removed; add a local mapping or disable the dataset.")
		case err != nil:
			return err
		}
		return audit.Record(identity.AuditRecord{Action: "scene_mapping.deleted", Outcome: auditevent.OutcomeOk,
			TargetType: "scene_mapping", TargetID: strconv.FormatInt(id, 10)})
	})
}

func (app *App) ListAnimeIDs(ctx context.Context, tvdbID int64) ([]gen.AnimeIdMapping, error) {
	rows, err := mappings.AnimeIDs(ctx, app.store.Catalog, tvdbID)
	if err != nil {
		return nil, problem(422, "validation_failed", "Enter a TVDB id.")
	}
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
	return out, nil
}

// mappingHealthCheck raises an issue for an enabled dataset that fails to
// update or whose records are more than 7 days old (MET-033).
type mappingHealthCheck struct{ app *App }

func (mappingHealthCheck) ID() string              { return "mapping_datasets" }
func (mappingHealthCheck) Scope() health.Scope     { return health.ScopeCluster }
func (mappingHealthCheck) Interval() time.Duration { return time.Hour }
func (mappingHealthCheck) Triggers() []string      { return []string{"metadata.mappings_updated"} }

func (check mappingHealthCheck) Run(ctx context.Context) ([]health.Issue, error) {
	rows, err := check.app.store.Catalog.MappingDataset.Query().Where(mappingdataset.EnabledEQ(true)).
		Order(ent.Asc(mappingdataset.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var issues []health.Issue
	for _, row := range rows {
		if row.RepoURL == "" {
			continue
		}
		args := map[string]any{"dataset": row.ID}
		if row.FetchedAt != nil {
			args["fetchedAt"] = row.FetchedAt.UTC().Format(time.RFC3339)
		}
		if row.LastError != "" {
			failing := map[string]any{"dataset": row.ID, "error": row.LastError}
			issues = append(issues, health.Issue{Code: "mapping_dataset_failing", Severity: health.SeverityWarning,
				Subject: row.ID, Args: failing})
		}
		if mappingStale(row, now) {
			issues = append(issues, health.Issue{Code: "mapping_dataset_stale", Severity: health.SeverityWarning,
				Subject: row.ID, Args: args})
		}
	}
	return issues, nil
}
