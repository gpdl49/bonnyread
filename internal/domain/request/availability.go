package request

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/gpdl49/bonnyread/internal/domain/library/wanted"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intentscope"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
)

const availabilityChanged = "request.availability_changed"

// AvailabilityChanged is the internal availability transition (DOM-091).
type AvailabilityChanged struct {
	Intent string        `json:"intent"`
	Slot   string        `json:"slot"`
	Old    wanted.Status `json:"old"`
	New    wanted.Status `json:"new"`
}

func availabilityRequests(catalog *ent.Client) *ent.IntentQuery {
	return catalog.Intent.Query().Where(repo.IsRequest, intent.StatusEQ(intent.StatusApproved)).
		WithScope().WithTargetEntity()
}

// requestAvailability uses the request's choices, independent of the title's
// monitoring, slot placement or specials flag. Older requests may target a
// season directly rather than storing it as scope under the series.
func requestAvailability(ctx context.Context, tx *store.Tx, row *ent.Intent, now time.Time) (wanted.Status, error) {
	target := wanted.Target{SlotDefinitionID: row.SlotDefinitionID, IncludeSpecials: &row.IncludeSpecials}
	if row.ItemID != nil {
		target.ItemID = *row.ItemID
	} else {
		node := row.Edges.TargetEntity
		target.EntityID = node.ID
		if node.Kind == entity.KindSeason {
			target.EntityID = *node.ParentID
			target.Scope = []int64{node.ID}
		} else {
			for _, season := range row.Edges.Scope {
				target.Scope = append(target.Scope, season.EntityID)
			}
		}
	}
	queries := wanted.Queries{Client: tx.Catalog, Now: func() time.Time { return now }}
	result, err := queries.Availability(ctx, target)
	return result.Status, err
}

// SeedAvailabilityNotices runs before the application starts serving or working.
// Legacy rows have a null marker. The transaction consumes those markers
// without publishing and is safe to repeat after an interrupted startup.
func (app *Service) SeedAvailabilityNotices(ctx context.Context) error {
	return app.store.Transact(ctx, func(tx *store.Tx) error {
		rows, err := availabilityRequests(tx.Catalog).Where(intent.AvailabilityNotifiedIsNil()).All(ctx)
		if err != nil {
			return err
		}
		now := app.clock()
		mark := store.Bind(tx.IsPostgres(), "UPDATE intents SET availability_notified = ? WHERE id = ?")
		for _, row := range rows {
			status, err := requestAvailability(ctx, tx, row, now)
			if err != nil {
				return err
			}
			if _, err := tx.SQL.ExecContext(ctx, mark, status == wanted.StatusComplete, row.ID); err != nil {
				return err
			}
		}
		_, err = tx.SQL.ExecContext(ctx, `UPDATE intents SET availability_notified = false
			WHERE origin = 'user_request' AND availability_notified IS NULL`)
		return err
	})
}

// BeforeAvailabilityChange captures only approved requests overlapping the
// changed coverage or membership. It compares the first and last state of
// each request in the transaction, including imports that replace a file.
func (app *Service) BeforeAvailabilityChange(ctx context.Context, tx *store.Tx, impact store.AvailabilityImpact) error {
	filter, err := affectedRequests(ctx, tx, impact)
	if err != nil || len(filter) == 0 {
		return err
	}
	query := availabilityRequests(tx.Catalog).Where(intent.Or(filter...))
	if impact.Slot != "" {
		query.Where(intent.SlotDefinitionIDEQ(impact.Slot))
	}
	rows, err := query.Order(intent.ByID()).All(ctx)
	if err != nil {
		return err
	}
	now := app.clock()
	for _, row := range rows {
		if err := tx.ObserveRequestAvailability(row.ID, func() (func() error, error) {
			old, err := requestAvailability(ctx, tx, row, now)
			return func() error { return checkAvailability(ctx, tx, row.ID, now, &old) }, err
		}); err != nil {
			return err
		}
	}
	return nil
}

func affectedRequests(ctx context.Context, tx *store.Tx, impact store.AvailabilityImpact) ([]predicate.Intent, error) {
	keys := make([]string, 0, len(impact.ItemIDs))
	seasons := make(map[store.AvailabilitySeason]struct{})
	for _, season := range impact.Seasons {
		seasons[season] = struct{}{}
	}
	if len(impact.ItemIDs) != 0 {
		for _, id := range impact.ItemIDs {
			keys = append(keys, model.ItemTargetKey(id))
		}
		episodes, err := tx.Catalog.Item.Query().Where(item.IDIn(impact.ItemIDs...), item.KindEQ(item.KindEpisode)).
			WithContainer().All(ctx)
		if err != nil {
			return nil, err
		}
		for _, episode := range episodes {
			season := episode.Edges.Container
			seasons[store.AvailabilitySeason{ID: season.ID, SeriesID: *season.ParentID, Specials: *season.Number == 0}] = struct{}{}
		}
	}
	var result []predicate.Intent
	if len(keys) != 0 {
		result = append(result, intent.TargetKeyIn(keys...))
	}
	for season := range seasons {
		scope := intent.Not(intent.HasScope())
		if season.ID != 0 {
			scope = intent.Or(scope, intent.HasScopeWith(intentscope.EntityIDEQ(season.ID)))
		}
		match := intent.And(intent.TargetKeyEQ(model.EntityTargetKey(season.SeriesID)), scope)
		if season.ID != 0 {
			match = intent.Or(match, intent.TargetKeyEQ(model.EntityTargetKey(season.ID)))
		}
		if season.Specials {
			match = intent.And(match, intent.IncludeSpecials(true))
		}
		result = append(result, match)
	}
	return result, nil
}

// A nil old status means the request just became eligible at approval or
// fulfilment. It can be notified at that point even if coverage did not change.
func checkAvailability(ctx context.Context, tx *store.Tx, id int64, now time.Time, old *wanted.Status) error {
	row, err := availabilityRequests(tx.Catalog).Where(intent.IDEQ(id)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	next, err := requestAvailability(ctx, tx, row, now)
	if err != nil {
		return err
	}
	owner := repo.RequesterOf(row)
	requestID := strconv.FormatInt(id, 10)
	if old != nil {
		if *old == next {
			return nil
		}
		change := AvailabilityChanged{Intent: requestID, Slot: row.SlotDefinitionID, Old: *old, New: next}
		if err := tx.Publish(ctx, "requests", availabilityChanged, change); err != nil {
			return err
		}
	}
	if next != wanted.StatusComplete || owner == "" {
		return nil
	}
	return publishAvailable(ctx, tx, row, owner)
}

func publishAvailable(ctx context.Context, tx *store.Tx, row *ent.Intent, owner string) error {
	// The conditional update arbitrates between transactions. The durable claim and
	// outbox record both roll back if anything in the transaction fails.
	claim, err := tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(), `
		UPDATE intents SET availability_notified = true WHERE id = ? AND availability_notified IS NOT TRUE`), row.ID)
	if err != nil {
		return err
	}
	if changed, err := claim.RowsAffected(); err != nil || changed == 0 {
		return err
	}
	requestID := strconv.FormatInt(row.ID, 10)
	data, err := json.Marshal(contract.RequestAvailabilityData{RequestID: requestID, SlotID: row.SlotDefinitionID, Status: "complete"})
	if err != nil {
		return err
	}
	return tx.Publish(ctx, "notifications", contract.RequestAvailable, contract.Source{
		Actor:   contract.Actor{Type: "system", ID: availabilityChanged},
		Subject: contract.Subject{Kind: "request", ID: requestID, Slot: row.SlotDefinitionID},
		OwnerID: owner, Data: data,
	})
}
