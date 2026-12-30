package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"context"
	"errors"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"log/slog"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/library"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// importListSyncInterval is how often the schedule checks for due lists.
// Each list syncs at most every sync_interval_s (at least an hour).
const importListSyncInterval = 15 * time.Minute

// importListSyncArgs runs one sync of the import lists (Flow 4.6). Force
// fetches every enabled list even when none is due.
type importListSyncArgs struct {
	Force bool `json:"force,omitempty"`
}

func (importListSyncArgs) Kind() string { return "import_list_sync" }

func (importListSyncArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{UniqueOpts: managed.IndexerPendingUnique()}
}

type importListSyncWorker struct {
	river.WorkerDefaults[importListSyncArgs]
	app *App
}

func (*importListSyncWorker) Timeout(*river.Job[importListSyncArgs]) time.Duration {
	return 15 * time.Minute
}

func (w *importListSyncWorker) Work(ctx context.Context, job *river.Job[importListSyncArgs]) error {
	_, err := w.app.SyncImportLists(ctx, job.Args.Force)
	return err
}

// importListHTTP replaces the outbound client in tests.
var importListHTTP library.HTTPDoer

// importListClient goes through the shared egress. List URLs are configured
// by an admin, so private addresses are allowed.
func (app *App) importListClient(ctx context.Context) (library.HTTPDoer, error) {
	if importListHTTP != nil {
		return importListHTTP, nil
	}
	proxy, _, err := settings.Proxy(ctx, app.store.Catalog, settings.Feeds(), nil)
	if err != nil {
		return nil, err
	}
	return httpx.New(httpx.Policy{Purpose: "import_lists", Host: "import-list", Class: httpx.AdminConfigured, Proxy: proxy,
		Timeout: time.Minute, MaxResponseBytes: 16 << 20, UserAgent: "bonnyread (+https://github.com/gpdl49/bonnyread)"})
}

// ImportListSyncReport is what one sync did.
type ImportListSyncReport struct {
	Lists     map[int64]store.ListSyncCounts
	Failed    map[int64]string
	Retracted bool
	Outcomes  []store.RetractionOutcome
	Fulfilled int
	Waiting   int
}

// SyncImportLists fetches every enabled list when any is due (or when
// forced), creates or re-activates their intents, retracts vanished entries
// only when every enabled list fetched successfully (DOM-094), and fulfils
// approved list intents. A list intent that cannot be fulfilled yet stays
// approved and is retried by the next sync; there is no failed state
// (DOM-067, DOM-068).
func (app *App) SyncImportLists(ctx context.Context, force bool) (ImportListSyncReport, error) {
	report := ImportListSyncReport{Lists: map[int64]store.ListSyncCounts{}, Failed: map[int64]string{}}
	var lists []*ent.ImportList
	if err := app.store.Transact(ctx, func(tx *store.Tx) (err error) {
		lists, err = tx.EnabledImportLists(ctx)
		return err
	}); err != nil {
		return report, err
	}
	now := app.clock()
	due := force
	for _, list := range lists {
		if list.LastFetchAt == nil || now.Sub(*list.LastFetchAt) >= time.Duration(list.SyncIntervalS)*time.Second {
			due = true
		}
	}
	if !due || len(lists) == 0 {
		return report, nil
	}
	client, err := app.importListClient(ctx)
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
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		present := map[int64]map[string]bool{}
		for _, list := range lists {
			if err := tx.RecordImportListFetch(ctx, list.ID, errs[list.ID], len(fetched[list.ID]), now); err != nil {
				return err
			}
			if errs[list.ID] != nil {
				continue
			}
			counts, more, err := tx.ApplyImportListEntries(ctx, list, fetched[list.ID], now)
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
		report.Outcomes, err = tx.RetractImportLists(ctx, present, now)
		return err
	})
	if err != nil {
		return report, err
	}
	for _, in := range pending {
		err := app.store.Transact(ctx, func(tx *store.Tx) error { return app.fulfilListIntent(ctx, tx, in.ID) })
		if err == nil {
			report.Fulfilled++
			continue
		}
		report.Waiting++
		slog.InfoContext(ctx, "Import list intent waits for fulfilment", "intent", in.ID, "reason", err.Error())
	}
	return report, nil
}

// errListFulfilment explains why an approved list intent is not fulfilled yet.
var errListFulfilment = errors.New("list intent cannot be fulfilled yet")

func waitFulfilment(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errListFulfilment, fmt.Sprintf(format, args...))
}

// fulfilListIntent applies one approved import_list or watchlist intent
// (DOM-068). A target already placed in the slot is attached. A new movie
// becomes the monitored movie; a new TV series is placed like a request with
// the all preset, in the P1 TV placement. Anything else waits.
func (app *App) fulfilListIntent(ctx context.Context, tx *store.Tx, id int64) error {
	in, err := tx.Catalog.Intent.Query().Where(intent.IDEQ(id), intent.StatusEQ(intent.StatusApproved), intent.FulfilledAtIsNil()).
		WithSlotDefinition().Only(ctx)
	if ent.IsNotFound(err) {
		return nil // decided, withdrawn or fulfilled meanwhile
	}
	if err != nil {
		return err
	}
	now := app.clock()
	placed := func(owner ...predicate.Title) (*ent.TitleSlot, error) {
		return tx.Catalog.TitleSlot.Query().Where(titleslot.SlotDefinitionIDEQ(in.SlotDefinitionID), titleslot.HasTitleWith(owner...)).Only(ctx)
	}
	switch {
	case in.ItemID != nil:
		existing, err := placed(title.ItemIDEQ(*in.ItemID))
		if err == nil {
			return tx.MarkIntentFulfilled(ctx, in.ID, existing.TitleID, now)
		}
		if !ent.IsNotFound(err) {
			return err
		}
		return app.fulfilListMovie(ctx, tx, in)
	case in.EntityID != nil:
		existing, err := placed(title.EntityIDEQ(*in.EntityID))
		if err == nil {
			return tx.MarkIntentFulfilled(ctx, in.ID, existing.TitleID, now)
		}
		if !ent.IsNotFound(err) {
			return err
		}
		return app.fulfilListSeries(ctx, tx, in)
	}
	return waitFulfilment("intent has no target")
}

func (app *App) fulfilListMovie(ctx context.Context, tx *store.Tx, in *ent.Intent) error {
	slot := in.Edges.SlotDefinition
	if slot.MediaKind != slotdefinition.MediaKindMovie || store.MovieSlotDefinitionID(slot.Name) != slot.ID {
		return waitFulfilment("slot %s is not a movie slot the movie model can place", slot.ID)
	}
	row, err := tx.Catalog.Item.Get(ctx, *in.ItemID)
	if err != nil {
		return err
	}
	if row.ReleaseAt == nil {
		return waitFulfilment("movie %d has no release year yet", row.ID)
	}
	ids, err := tx.Catalog.ExternalID.Query().Where(externalid.ItemIDEQ(row.ID), externalid.StateEQ(externalid.StateActive)).All(ctx)
	if err != nil {
		return err
	}
	var external []string
	for _, id := range ids {
		external = append(external, id.Provider+":"+id.Value)
	}
	movie, err := store.CreateMovie(ctx, tx, store.MovieInput{Title: row.Title, Year: row.ReleaseAt.Year(), Slot: slot.Name,
		ExternalIDs: external, IntentRecorded: true})
	if errors.Is(err, store.ErrMovieExists) || errors.Is(err, store.ErrMovieHasNoSlot) {
		return waitFulfilment("%v", err)
	}
	if err != nil {
		return err
	}
	owner, err := tx.Catalog.Title.Query().Where(title.ItemIDEQ(movie.ID)).Only(ctx)
	if err != nil {
		return err
	}
	return tx.MarkIntentFulfilled(ctx, in.ID, owner.ID, app.clock())
}

func (app *App) fulfilListSeries(ctx context.Context, tx *store.Tx, in *ent.Intent) error {
	if in.Edges.SlotDefinition.MediaKind != slotdefinition.MediaKindTv {
		return waitFulfilment("slot %s is not a TV slot", in.SlotDefinitionID)
	}
	if in.Preset == nil || *in.Preset != intent.PresetAll {
		return waitFulfilment("only the all preset can be fulfilled")
	}
	scope := request.Scope{Kind: slotdefinition.MediaKindTv, SlotID: in.SlotDefinitionID, EntityID: *in.EntityID, IncludeSpecials: in.IncludeSpecials}
	ri, err := request.New(fmt.Sprintf("import_list:%d", in.ID), scope)
	if err != nil {
		return err
	}
	plan, err := planTVRequest(ctx, tx, ri, string(intent.PresetAll), in.SearchOnFulfil)
	if err != nil {
		return waitFulfilment("%v", err)
	}
	if len(plan.Seasons) == 0 {
		return waitFulfilment("the series has no known seasons")
	}
	root, err := repo.SeriesRoot(ctx, tx, plan.SeriesID, in.SlotDefinitionID)
	if err != nil {
		return err
	}
	if root == "" {
		root = tvMonitoringRootID
	}
	searches, err := executeTVRequestPlan(ctx, tx, ri, plan, tvRequestExecutionOptions{Preset: plan.Preset, SearchOnFulfil: plan.SearchOnFulfil, AuthorizedRootID: root})
	if err != nil {
		return waitFulfilment("%v", err)
	}
	for _, target := range searches {
		if err := app.queueRequestTVSearch(ctx, tx, target.ItemSlotID); err != nil {
			return err
		}
	}
	owner, err := tx.Catalog.Title.Query().Where(title.EntityIDEQ(plan.SeriesID)).Only(ctx)
	if err != nil {
		return err
	}
	return tx.MarkIntentFulfilled(ctx, in.ID, owner.ID, app.clock())
}
