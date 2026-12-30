package mappings

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/platform/registry"

	"context"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/feed"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mappingdataset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/scenemapping"
)

// Mapping datasets (08-metadata MET-025 to MET-033) are fetched at runtime
// from GitHub, pinned by commit, verified against the Git blob ID and stored
// in the database. The legal review of MET-029 is still open; nothing is
// embedded or shipped.

// Service manages mapping datasets and the jobs that keep them current.
type Service struct {
	db      *store.Store
	audit   identity.AuditTransaction
	proxy   httpx.ProxyResolver
	project func(context.Context, *store.Tx) error
}

func NewService(db *store.Store, audit identity.AuditTransaction, proxy httpx.ProxyResolver, project func(context.Context, *store.Tx) error) *Service {
	return &Service{db: db, audit: audit, proxy: proxy, project: project}
}

func UpdateKind() schedule.Kind {
	return schedule.Kind{Name: (mappingUpdateArgs{}).Kind(), Priority: schedule.PriorityBackground, UniqueOpts: managed.IndexerPendingUnique()}
}

func FollowKind() schedule.Kind {
	return schedule.Kind{Name: (mappingsFollowArgs{}).Kind(), Priority: schedule.PriorityBackground}
}

func (service *Service) RegisterJobs(r *registry.Registrar) error {
	update, follow := UpdateKind(), FollowKind()
	return errors.Join(
		registry.Job(r, &mappingUpdateWorker{service: service}, registry.JobOptions{Schedule: &update}),
		registry.Job(r, &mappingsFollowWorker{service: service}, registry.JobOptions{Schedule: &follow}),
	)
}

// mappingUpdateArgs runs the update job of one dataset.
type mappingUpdateArgs struct {
	Dataset string `json:"dataset" river:"unique"`
}

func (mappingUpdateArgs) Kind() string { return "mapping_dataset_update" }

type mappingUpdateWorker struct {
	river.WorkerDefaults[mappingUpdateArgs]
	service *Service
}

func (w *mappingUpdateWorker) Timeout(*river.Job[mappingUpdateArgs]) time.Duration {
	return 10 * time.Minute
}

func (w *mappingUpdateWorker) Work(ctx context.Context, job *river.Job[mappingUpdateArgs]) error {
	result, err := w.service.mappingUpdater().Update(ctx, job.Args.Dataset)
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrDisabled),
		errors.Is(err, ErrVersion), errors.Is(err, ErrNotConfigured):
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
	service *Service
}

func (w *mappingsFollowWorker) Work(ctx context.Context, _ *river.Job[mappingsFollowArgs]) error {
	return w.service.Follow(ctx)
}

func (service *Service) Follow(ctx context.Context) error {
	return service.db.Transact(ctx, func(tx *store.Tx) error {
		rows, err := tx.Catalog.MappingDataset.Query().All(ctx)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		for _, row := range rows {
			if !Due(row, now) {
				continue
			}
			if _, err := service.db.Queue.InsertTx(ctx, tx.SQL, mappingUpdateArgs{Dataset: row.ID},
				&river.InsertOpts{UniqueOpts: managed.IndexerPendingUnique()}); err != nil {
				return err
			}
		}
		return service.project(ctx, tx)
	})
}

// FollowSchedule is the system schedule of the follow check
// (PLT-046). A fresh install fetches within the hour. Each dataset's own interval (6 h by default, MET-028) decides
// whether the hourly tick fetches it.
var FollowSchedule = schedule.Def{
	Key: "system:mapping_datasets_follow", Kind: mappingsFollowArgs{}.Kind(),
	SpecKind: schedule.Cron, Spec: "40 * * * *", TZ: "UTC", Overlap: schedule.Skip,
}

// Tests may direct feed requests to a fixture origin.
var (
	mappingRawOrigin = DefaultRawOrigin
	mappingAPIOrigin = feed.DefaultAPIOrigin
)

func (service *Service) mappingUpdater() *Updater {
	return &Updater{Store: service.db, Fetcher: func(ctx context.Context) (Fetcher, error) {
		apiClient, err := service.mappingClient(ctx, "api.github.com", mappingAPIOrigin != feed.DefaultAPIOrigin, feed.MaxAPIBytes)
		if err != nil {
			return Fetcher{}, err
		}
		rawClient, err := service.mappingClient(ctx, "raw.githubusercontent.com", mappingRawOrigin != DefaultRawOrigin, MaxFileBytes+1)
		if err != nil {
			return Fetcher{}, err
		}
		return Fetcher{API: apiClient, Raw: rawClient, APIOrigin: mappingAPIOrigin, RawOrigin: mappingRawOrigin}, nil
	}}
}

// mappingClient follows the definition feeds' egress policy: the default
// proxy when one is configured, else a direct client restricted to public
// addresses.
func (service *Service) mappingClient(ctx context.Context, host string, stubbed bool, maxBytes int64) (*httpx.Client, error) {
	proxy, _, err := service.proxy(ctx)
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

type DatasetView struct {
	Row             *ent.MappingDataset
	Stale           bool
	ContributionURL string
}

func datasetView(row *ent.MappingDataset, now time.Time) DatasetView {
	result := DatasetView{Row: row, Stale: mappingStale(row, now)}
	if row.Format == mappingdataset.FormatSceneMappings {
		result.ContributionURL = ContributionURL(row)
	}
	return result
}

type DatasetUpdate struct {
	Enabled, Follow                                *bool
	RepoURL, Path, Ref, PinnedCommit, PinnedSha256 *string
	RefreshIntervalMinutes                         *int
}

var (
	ErrDatasetSettings = errors.New("mapping dataset must be enabled and configured")
	ErrSceneNotFound   = errors.New("scene mapping not found")
	ErrAnimeLookup     = errors.New("could not list anime IDs")
)

type DatasetValidationError string

func (err DatasetValidationError) Error() string { return string(err) }

const (
	InvalidRepository DatasetValidationError = "invalid mapping repository"
	InvalidPath       DatasetValidationError = "invalid mapping dataset path"
	InvalidCommit     DatasetValidationError = "invalid mapping dataset commit"
	InvalidSHA256     DatasetValidationError = "invalid mapping dataset SHA256"
	PinRequired       DatasetValidationError = "mapping dataset commit required"
	InvalidInterval   DatasetValidationError = "invalid mapping refresh interval"
)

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
	return now.Sub(since) > StaleAfter
}

func (service *Service) ListMappingDatasets(ctx context.Context) ([]DatasetView, error) {
	rows, err := service.db.Catalog.MappingDataset.Query().Order(ent.Asc(mappingdataset.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	out := make([]DatasetView, 0, len(rows))
	for _, row := range rows {
		out = append(out, datasetView(row, now))
	}
	return out, nil
}

func (service *Service) UpdateMappingDataset(ctx context.Context, id string, matches func(int) bool, input DatasetUpdate) (out DatasetView, err error) {
	err = service.audit(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.MappingDataset.Get(ctx, id)
		if err != nil {
			if ent.IsNotFound(err) {
				return ErrNotFound
			}
			return err
		}
		if !matches(row.Version) {
			return ErrVersion
		}
		next := *row
		if input.Enabled != nil {
			next.Enabled = *input.Enabled
		}
		if input.Follow != nil {
			next.Follow = *input.Follow
		}
		if input.RepoURL != nil {
			next.RepoURL = *input.RepoURL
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
		case next.RepoURL != "" && !ValidRepoURL(next.RepoURL):
			return InvalidRepository
		case !ValidPath(next.Path):
			return InvalidPath
		case next.PinnedCommit != "" && !ValidCommit(next.PinnedCommit):
			return InvalidCommit
		case next.PinnedSha256 != "" && !ValidSHA256(next.PinnedSha256):
			return InvalidSHA256
		case !next.Follow && next.PinnedCommit == "":
			return PinRequired
		case next.RefreshIntervalMin < 60:
			return InvalidInterval
		}
		saved, err := tx.Catalog.MappingDataset.UpdateOne(row).Where(mappingdataset.VersionEQ(row.Version)).
			SetEnabled(next.Enabled).SetFollow(next.Follow).SetRepoURL(next.RepoURL).SetPath(next.Path).SetRef(next.Ref).
			SetPinnedCommit(next.PinnedCommit).SetPinnedSha256(next.PinnedSha256).SetRefreshIntervalMin(next.RefreshIntervalMin).
			SetVersion(row.Version + 1).Save(ctx)
		if ent.IsNotFound(err) {
			return ErrVersion
		}
		if err != nil {
			return err
		}
		if saved.Enabled && saved.RepoURL != "" {
			if _, err := service.db.Queue.InsertTx(ctx, tx.SQL, mappingUpdateArgs{Dataset: id}, nil); err != nil {
				return err
			}
		}
		// Enabling or disabling a scene dataset changes the projected titles.
		if saved.Format == mappingdataset.FormatSceneMappings && saved.Enabled != row.Enabled {
			if err := service.project(ctx, tx); err != nil {
				return err
			}
		}
		if err := tx.Publish(ctx, "health", "metadata.mappings_updated", map[string]any{
			"type": "metadata.mappings_updated", "dataset": id, "commit": ""}); err != nil {
			return err
		}
		out = datasetView(saved, time.Now())
		return audit.Record(identity.AuditRecord{Action: "mapping_dataset.updated", Outcome: auditevent.OutcomeOk,
			TargetType: "mapping_dataset", TargetID: id})
	})
	return out, err
}

func (service *Service) RefreshMappingDataset(ctx context.Context, id string) (out DatasetView, err error) {
	err = service.db.Transact(ctx, func(tx *store.Tx) error {
		row, err := tx.Catalog.MappingDataset.Get(ctx, id)
		if err != nil {
			if ent.IsNotFound(err) {
				return ErrNotFound
			}
			return err
		}
		if !row.Enabled || row.RepoURL == "" {
			return ErrDatasetSettings
		}
		if _, err := service.db.Queue.InsertTx(ctx, tx.SQL, mappingUpdateArgs{Dataset: id},
			&river.InsertOpts{UniqueOpts: managed.IndexerPendingUnique()}); err != nil {
			return err
		}
		out = datasetView(row, time.Now())
		return nil
	})
	return out, err
}

type SceneView struct {
	Row             *ent.SceneMapping
	ContributionURL string
}

func sceneView(row *ent.SceneMapping, scene *ent.MappingDataset) SceneView {
	result := SceneView{Row: row}
	if row.Origin == scenemapping.OriginUser {
		result.ContributionURL = ContributionURL(scene)
	}
	return result
}

func (service *Service) ListSceneMappings(ctx context.Context, tvdbID int64) ([]SceneView, error) {
	catalog := service.db.Catalog
	rows, err := catalog.SceneMapping.Query().Where(scenemapping.TvdbIDEQ(tvdbID)).
		Order(ent.Asc(scenemapping.FieldOrigin), ent.Asc(scenemapping.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	scene, err := catalog.MappingDataset.Query().Where(mappingdataset.IDEQ(SceneDatasetID)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, err
	}
	out := make([]SceneView, 0, len(rows))
	for _, origin := range []bool{true, false} { // local first
		for _, row := range rows {
			if (row.Origin == scenemapping.OriginUser) == origin {
				out = append(out, sceneView(row, scene))
			}
		}
	}
	return out, nil
}

func (service *Service) CreateSceneMapping(ctx context.Context, record SceneRecord) (out SceneView, err error) {
	err = service.audit(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := CreateLocal(ctx, tx.Catalog, record)
		if err != nil {
			return err
		}
		scene, err := tx.Catalog.MappingDataset.Query().Where(mappingdataset.IDEQ(SceneDatasetID)).Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		out = sceneView(row, scene)
		return audit.Record(identity.AuditRecord{Action: "scene_mapping.created", Outcome: auditevent.OutcomeOk,
			TargetType: "scene_mapping", TargetID: strconv.FormatInt(row.ID, 10)})
	})
	return out, err
}

func (service *Service) DeleteSceneMapping(ctx context.Context, id int64) error {
	return service.audit(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		err := DeleteLocal(ctx, tx.Catalog, id)
		switch {
		case ent.IsNotFound(err):
			return ErrSceneNotFound
		case err != nil:
			return err
		}
		return audit.Record(identity.AuditRecord{Action: "scene_mapping.deleted", Outcome: auditevent.OutcomeOk,
			TargetType: "scene_mapping", TargetID: strconv.FormatInt(id, 10)})
	})
}

func (service *Service) ListAnimeIDs(ctx context.Context, tvdbID int64) ([]*ent.AnimeIDMap, error) {
	rows, err := AnimeIDs(ctx, service.db.Catalog, tvdbID)
	if err != nil {
		return nil, ErrAnimeLookup
	}
	return rows, nil
}

// HealthCheck raises an issue for an enabled dataset that fails to
// update or whose records are more than 7 days old (MET-033).
type HealthCheck struct{ Catalog *ent.Client }

func (HealthCheck) ID() string              { return "mapping_datasets" }
func (HealthCheck) Scope() health.Scope     { return health.ScopeCluster }
func (HealthCheck) Interval() time.Duration { return time.Hour }
func (HealthCheck) Triggers() []string      { return []string{"metadata.mappings_updated"} }

func (check HealthCheck) Run(ctx context.Context) ([]health.Issue, error) {
	rows, err := check.Catalog.MappingDataset.Query().Where(mappingdataset.EnabledEQ(true)).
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
