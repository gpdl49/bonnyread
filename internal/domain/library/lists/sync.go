package lists

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	libraryrepo "github.com/gpdl49/bonnyread/internal/domain/library/repo"

	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/library"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// importListSyncInterval is how often the schedule checks for due lists.
// Each list syncs at most every sync_interval_s (at least an hour).
const importListSyncInterval = 15 * time.Minute

// SyncArgs runs one sync of the import lists (Flow 4.6). Force
// fetches every enabled list even when none is due.
type SyncArgs struct {
	Force bool `json:"force,omitempty"`
}

func (SyncArgs) Kind() string { return "import_list_sync" }

func (SyncArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{UniqueOpts: managed.IndexerPendingUnique()}
}

type syncWorker struct {
	river.WorkerDefaults[SyncArgs]
	service func() *Service
}

func (*syncWorker) Timeout(*river.Job[SyncArgs]) time.Duration {
	return 15 * time.Minute
}

func (w *syncWorker) Work(ctx context.Context, job *river.Job[SyncArgs]) error {
	_, err := w.service().SyncImportLists(ctx, job.Args.Force)
	return err
}

// ImportListSyncReport is what one sync did.
type ImportListSyncReport struct {
	Lists     map[int64]libraryrepo.ListSyncCounts
	Failed    map[int64]string
	Retracted bool
	Outcomes  []libraryrepo.RetractionOutcome
	Fulfilled int
	Waiting   int
}

// SyncImportLists fetches every enabled list when any is due (or when
// forced), creates or re-activates their intents, retracts vanished entries
// only when every enabled list fetched successfully (DOM-094), and fulfils
// approved list intents. A list intent that cannot be fulfilled yet stays
// approved and is retried by the next sync; there is no failed state
// (DOM-067, DOM-068).
func (service *Service) SyncImportLists(ctx context.Context, force bool) (ImportListSyncReport, error) {
	report := ImportListSyncReport{Lists: map[int64]libraryrepo.ListSyncCounts{}, Failed: map[int64]string{}}
	var lists []*ent.ImportList
	if err := service.store.Transact(ctx, func(tx *store.Tx) (err error) {
		lists, err = libraryrepo.EnabledImportLists(ctx, tx)
		return err
	}); err != nil {
		return report, err
	}
	now := service.now()
	due := force
	for _, list := range lists {
		if list.LastFetchAt == nil || now.Sub(*list.LastFetchAt) >= time.Duration(list.SyncIntervalS)*time.Second {
			due = true
		}
	}
	if !due || len(lists) == 0 {
		return report, nil
	}
	client, err := service.client(ctx)
	if err != nil {
		return report, err
	}
	fetched := map[int64][]library.ListEntry{}
	errs := map[int64]error{}
	for _, list := range lists {
		provider, err := library.ListProviderFor(list.Provider)
		if err == nil {
			fetched[list.ID], err = provider.Fetch(ctx, client, string(list.MediaKind), list.Settings)
		}
		if err != nil {
			errs[list.ID] = err
			report.Failed[list.ID] = err.Error()
		}
	}
	var pending []*ent.Intent
	err = service.store.Transact(ctx, func(tx *store.Tx) error {
		present := map[int64]map[string]bool{}
		for _, list := range lists {
			if err := libraryrepo.RecordImportListFetch(ctx, tx, list.ID, errs[list.ID], len(fetched[list.ID]), now); err != nil {
				return err
			}
			if errs[list.ID] != nil {
				continue
			}
			counts, more, err := libraryrepo.ApplyImportListEntries(ctx, tx, list, fetched[list.ID], now)
			if err != nil {
				return err
			}
			report.Lists[list.ID] = counts
			pending = append(pending, more...)
			refs := map[string]bool{}
			for _, entry := range fetched[list.ID] {
				refs[entry.Ref.String()] = true
			}
			present[list.ID] = refs
		}
		if len(errs) > 0 {
			return nil // Flow 4.6 step 2: no retraction after any failure.
		}
		report.Retracted = true
		report.Outcomes, err = libraryrepo.RetractImportLists(ctx, tx, present, now)
		return err
	})
	if err != nil {
		return report, err
	}
	for _, in := range pending {
		err := service.store.Transact(ctx, func(tx *store.Tx) error { return service.FulfilIntent(ctx, tx, in.ID) })
		if err == nil {
			report.Fulfilled++
			continue
		}
		report.Waiting++
		slog.InfoContext(ctx, "Import list intent waits for fulfilment", "intent", in.ID, "reason", err.Error())
	}
	return report, nil
}

// ErrListFulfilment explains why an approved list intent is not fulfilled yet.
var ErrListFulfilment = errors.New("list intent cannot be fulfilled yet")

func WaitFulfilment(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrListFulfilment, fmt.Sprintf(format, args...))
}

// fulfilListIntent applies one approved import_list or watchlist intent
// (DOM-068). A target already placed in the slot is attached. A new movie
// becomes the monitored movie; a new TV series is placed like a request with
// the all preset, in the P1 TV placement. Anything else waits.
func (service *Service) FulfilIntent(ctx context.Context, tx *store.Tx, id int64) error {
	in, err := tx.Catalog.Intent.Query().Where(intent.IDEQ(id), intent.StatusEQ(intent.StatusApproved), intent.FulfilledAtIsNil()).
		WithSlotDefinition().Only(ctx)
	if ent.IsNotFound(err) {
		return nil // decided, withdrawn or fulfilled meanwhile
	}
	if err != nil {
		return err
	}
	now := service.now()
	placed := func(owner ...predicate.Title) (*ent.TitleSlot, error) {
		return tx.Catalog.TitleSlot.Query().Where(titleslot.SlotDefinitionIDEQ(in.SlotDefinitionID), titleslot.HasTitleWith(owner...)).Only(ctx)
	}
	switch {
	case in.ItemID != nil:
		existing, err := placed(title.ItemIDEQ(*in.ItemID))
		if err == nil {
			return libraryrepo.MarkIntentFulfilled(ctx, tx, in.ID, existing.TitleID, now)
		}
		if !ent.IsNotFound(err) {
			return err
		}
		return service.movie.FulfilList(ctx, tx, in)
	case in.EntityID != nil:
		existing, err := placed(title.EntityIDEQ(*in.EntityID))
		if err == nil {
			return libraryrepo.MarkIntentFulfilled(ctx, tx, in.ID, existing.TitleID, now)
		}
		if !ent.IsNotFound(err) {
			return err
		}
		return service.series.FulfilList(ctx, tx, in)
	}
	return WaitFulfilment("intent has no target")
}

type Fulfiller interface {
	FulfilList(context.Context, *store.Tx, *ent.Intent) error
}

type Service struct {
	store  *store.Store
	now    func() time.Time
	client func(context.Context) (library.HTTPDoer, error)
	movie  Fulfiller
	series Fulfiller
}

func New(db *store.Store, now func() time.Time, client func(context.Context) (library.HTTPDoer, error), movie, series Fulfiller) *Service {
	return &Service{store: db, now: now, client: client, movie: movie, series: series}
}

func Register(r *registry.Registrar, service func() *Service) error {
	kind := schedule.KindOf(SyncArgs{})
	return registry.Job(r, &syncWorker{service: service}, registry.JobOptions{Schedule: &kind})
}

func Schedule() schedule.Def {
	return schedule.Def{Key: "system:import_lists.sync", Kind: (SyncArgs{}).Kind(), SpecKind: schedule.Interval,
		Spec: importListSyncInterval.String(), Overlap: schedule.Skip}
}

func HTTPClient(ctx context.Context, catalog *ent.Client) (library.HTTPDoer, error) {
	proxy, _, err := settings.Proxy(ctx, catalog, settings.Feeds(), nil)
	if err != nil {
		return nil, err
	}
	return httpx.New(httpx.Policy{Purpose: "import_lists", Host: "import-list", Class: httpx.AdminConfigured, Proxy: proxy,
		Timeout: time.Minute, MaxResponseBytes: 16 << 20, UserAgent: "bonnyread (+https://github.com/gpdl49/bonnyread)"})
}
