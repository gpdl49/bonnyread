package profiles

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

const holdChangeBatch = 128

type holdChangeArgs struct {
	Generation  int       `json:"generation"`
	CommittedAt time.Time `json:"committedAt"`
	Through     int64     `json:"through"`
	After       int64     `json:"after,omitempty"`
	MovieSlot   string    `json:"movieSlot,omitempty"`
	TVSlot      string    `json:"tvSlot,omitempty"`
	MediaKind   string    `json:"mediaKind,omitempty"`
	ProfileIDs  []int64   `json:"profileIds,omitempty"`
	DelayID     int64     `json:"delayId,omitempty"`
}

func (holdChangeArgs) Kind() string { return "profile_holds_changed" }

// OnPublish enqueues one bounded sweep in the same transaction as the
// policy change. Existing holds define the sweep's high-water mark: later
// candidates already pass through a fresh evaluation in the grab transaction.
func (app *Service) OnPublish(ctx context.Context, tx *store.Tx, event *ent.Event) error {
	if event.Type != "profiles.changed" {
		return nil
	}
	var scope struct {
		Generation       int     `json:"generation"`
		Action           string  `json:"action"`
		Kind             string  `json:"kind"`
		ID               int64   `json:"id"`
		ProfileIDs       []int64 `json:"profileIds"`
		Slot             string  `json:"slot"`
		SlotDefinitionID string  `json:"slotDefinitionId"`
		MediaKind        string  `json:"mediaKind"`
	}
	if err := json.Unmarshal(event.Data, &scope); err != nil {
		return err
	}
	if scope.Generation == 0 || scope.Action == "created" || scope.Kind == "custom_format" && len(scope.ProfileIDs) == 0 {
		return nil
	}
	query := tx.Catalog.PendingGrab.Query()
	args := holdChangeArgs{Generation: scope.Generation, CommittedAt: event.CreatedAt, MovieSlot: scope.Slot, TVSlot: scope.SlotDefinitionID, MediaKind: scope.MediaKind}
	switch scope.Kind {
	case "delay_profile":
		args.DelayID = scope.ID
		args.ProfileIDs = scope.ProfileIDs
	case "custom_format", "quality_profile":
		args.ProfileIDs = scope.ProfileIDs
	}
	ids, err := query.Order(ent.Desc(pendinggrab.FieldID)).Limit(1).IDs(ctx)
	if err != nil || len(ids) == 0 {
		return err
	}
	args.Through = ids[0]
	_, err = app.store.Queue.InsertTx(ctx, tx.SQL, args, nil)
	return err
}

func (args holdChangeArgs) scope(query *ent.PendingGrabQuery) *ent.PendingGrabQuery {
	switch {
	case args.MovieSlot != "":
		return query.Where(pendinggrab.TitleSlotIDIsNil(), pendinggrab.SlotEQ(args.MovieSlot))
	case args.TVSlot != "":
		return query.Where(pendinggrab.TitleSlotIDNotNil(), pendinggrab.SlotEQ(args.TVSlot))
	case args.MediaKind == "movie":
		return query.Where(pendinggrab.TitleSlotIDIsNil())
	case args.MediaKind == "tv":
		return query.Where(pendinggrab.TitleSlotIDNotNil())
	case len(args.ProfileIDs) > 0 || args.DelayID > 0:
		return query.Where(args.affectedPlacement)
	default:
		return query
	}
}

// Match a TV hold's placement directly. Movie holds identify a movie Item,
// so join through the ItemSlot whose definition owns that placement.
func (args holdChangeArgs) affectedPlacement(holds *sql.Selector) {
	placements := sql.Table(titleslot.Table)
	slots := sql.Table(itemslot.Table)
	profileIDs := make([]any, len(args.ProfileIDs))
	for i, id := range args.ProfileIDs {
		profileIDs[i] = id
	}
	affected := sql.In(placements.C(titleslot.FieldQualityProfileID), profileIDs...)
	if args.DelayID > 0 {
		bindings := sql.Table(delayslot.Table)
		slotDelay := sql.Select(bindings.C(delayslot.FieldID)).From(bindings).Where(sql.And(
			sql.EQ(bindings.C(delayslot.FieldDelayProfileID), args.DelayID),
			sql.ColumnsEQ(bindings.C(delayslot.FieldSlot), holds.C(pendinggrab.FieldSlot)),
			sql.Or(
				sql.And(sql.IsNull(holds.C(pendinggrab.FieldTitleSlotID)), sql.EQ(bindings.C(delayslot.FieldMediaKind), "movie")),
				sql.And(sql.NotNull(holds.C(pendinggrab.FieldTitleSlotID)), sql.EQ(bindings.C(delayslot.FieldMediaKind), "tv")),
			),
		))
		affected = sql.Or(affected, sql.EQ(placements.C(titleslot.FieldDelayProfileOverrideID), args.DelayID))
		holds.Where(sql.Or(sql.Exists(slotDelay), placementMatch(holds, placements, slots, affected)))
		return
	}
	holds.Where(placementMatch(holds, placements, slots, affected))
}

func placementMatch(holds *sql.Selector, placements, slots *sql.SelectTable, affected *sql.Predicate) *sql.Predicate {
	moviePlacement := sql.Select(slots.C(itemslot.FieldID)).From(slots).Where(sql.And(
		sql.ColumnsEQ(slots.C(itemslot.FieldTitleSlotID), placements.C(titleslot.FieldID)),
		sql.ColumnsEQ(slots.C(itemslot.FieldItemID), holds.C(pendinggrab.FieldItemID)),
	))
	return sql.Exists(sql.Select(placements.C(titleslot.FieldID)).From(placements).Where(sql.And(affected,
		sql.Or(sql.ColumnsEQ(placements.C(titleslot.FieldID), holds.C(pendinggrab.FieldTitleSlotID)),
			sql.And(sql.IsNull(holds.C(pendinggrab.FieldTitleSlotID)), sql.Exists(moviePlacement))))))
}

type holdChangeWorker struct {
	river.WorkerDefaults[holdChangeArgs]
	app *Service
}

func (w *holdChangeWorker) Work(ctx context.Context, job *river.Job[holdChangeArgs]) error {
	fence, err := w.app.store.Claim(ctx, "profile-holds:"+strconv.Itoa(job.Args.Generation), job.JobRow)
	if err != nil {
		return err
	}
	return store.Complete(ctx, w.app.store, fence, job, func(tx *store.Tx) error {
		args := job.Args
		ctx := evaluation.WithHoldPolicyChange(ctx, args.Generation, args.CommittedAt)
		query := tx.Catalog.PendingGrab.Query().Where(pendinggrab.IDGT(args.After), pendinggrab.IDLTE(args.Through))
		ids, err := query.Order(ent.Asc(pendinggrab.FieldID)).Limit(holdChangeBatch).IDs(ctx)
		if err != nil || len(ids) == 0 {
			return err
		}
		batch := args.scope(tx.Catalog.PendingGrab.Query().Where(pendinggrab.IDIn(ids...)))
		if err := w.app.holds.Movie(ctx, tx, batch.Clone().Where(pendinggrab.TitleSlotIDIsNil())); err != nil {
			return err
		}
		if err := w.app.holds.TV(ctx, tx, batch); err != nil {
			return err
		}
		if len(ids) < holdChangeBatch || ids[len(ids)-1] == args.Through {
			return nil
		}
		args.After = ids[len(ids)-1]
		_, err = w.app.store.Queue.InsertTx(ctx, tx.SQL, args, nil)
		return err
	})
}
