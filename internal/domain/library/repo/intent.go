package repo

import (
	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// ErrIntentStateConflict means that an intent is missing or no longer in the
// state a transition expected.
var ErrIntentStateConflict = errors.New("intent missing or no longer in expected state")

// TransitionIntent applies a DOM-067 status change. actor is recorded as the
// decider of an approval or decline; reason is only stored with a decline.
func TransitionIntent(ctx context.Context, tx *store.Tx, id int64, from, to model.Status, actor, reason string, now time.Time) error {
	if err := model.ValidateTransition(from, to); err != nil {
		return err
	}
	if reason != "" && to != model.StatusDeclined {
		return errors.New("only a decline carries a reason")
	}
	now = now.UTC().Truncate(time.Microsecond)
	update := tx.Catalog.Intent.Update().Where(intent.IDEQ(id), intent.StatusEQ(intent.Status(from))).
		SetStatus(intent.Status(to)).SetUpdatedAt(now)
	switch to {
	case model.StatusWithdrawn:
		update.SetWithdrawnAt(now)
	default:
		update.SetDecidedAt(now)
		if actor != "" {
			update.SetDecidedBy(actor)
		}
		if reason != "" {
			update.SetDeclineReason(reason)
		}
	}
	n, err := update.Save(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrIntentStateConflict
	}
	return nil
}

// TitlesWithoutActiveIntent reads the DOM-052 filter outside a transaction.
func TitlesWithoutActiveIntent(ctx context.Context, db *store.Store) ([]int64, error) {
	return catalogrow.TitlesWithoutActiveIntent(ctx, db.State.DB)
}

// TitleIntents returns every non-request Intent of a Title, oldest first, including those
// recorded before the Title existed for its target.
func TitleIntents(ctx context.Context, tx *store.Tx, owner *ent.Title) ([]*ent.Intent, error) {
	// Requests are listed by activeTitleRequests, which also covers seasons
	// and episodes.
	q := tx.Catalog.Intent.Query().Where(intent.OriginNEQ(intent.OriginUserRequest))
	switch {
	case owner.EntityID != nil:
		q.Where(intent.Or(intent.TitleIDEQ(owner.ID), intent.EntityIDEQ(*owner.EntityID)))
	case owner.ItemID != nil:
		q.Where(intent.Or(intent.TitleIDEQ(owner.ID), intent.ItemIDEQ(*owner.ItemID)))
	default:
		q.Where(intent.TitleIDEQ(owner.ID))
	}
	return q.Order(ent.Asc(intent.FieldID)).All(ctx)
}
