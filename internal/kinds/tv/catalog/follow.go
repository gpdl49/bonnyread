package catalog

import (
	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/follow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

var (
	ErrTVFollowTarget   = errors.New("follow requires a TV series or season and a TV slot")
	ErrTVFollowSpecials = errors.New("monitoring a specials season requires explicit inclusion")
)

// TVFollowPolicy applies to future members. SearchOnAdd is independent of
// the one-time search-on-fulfil choice on the originating request.
type TVFollowPolicy struct {
	Admission   follow.Admission
	Monitor     follow.Monitor
	SearchOnAdd bool
}

// EnsureTVFollow reuses an identical Follow without touching its timestamps.
// A different existing policy requires a separate explicit policy edit.
// includeSpecials is the caller's resolved permission to monitor season zero.
// Store.Transact serializes read-then-write commands on both dialects.
func EnsureTVFollow(ctx context.Context, tx *store.Tx, entityID int64, slotID string, policy TVFollowPolicy, includeSpecials bool) (*ent.Follow, bool, error) {
	if err := follow.AdmissionValidator(policy.Admission); err != nil {
		return nil, false, err
	}
	if err := follow.MonitorValidator(policy.Monitor); err != nil {
		return nil, false, err
	}
	target, err := tx.Catalog.Entity.Query().Where(entity.IDEQ(entityID), entity.Or(
		entity.KindEQ(entity.KindSeries), entity.And(entity.KindEQ(entity.KindSeason), entity.HasParentWith(entity.KindEQ(entity.KindSeries))))).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, false, ErrTVFollowTarget
	}
	if err != nil {
		return nil, false, err
	}
	if target.Kind == entity.KindSeason && target.Number != nil && *target.Number == 0 && policy.Monitor == follow.MonitorAll && !includeSpecials {
		return nil, false, ErrTVFollowSpecials
	}
	valid, err := tx.Catalog.SlotDefinition.Query().Where(slotdefinition.IDEQ(slotID), slotdefinition.MediaKindEQ(slotdefinition.MediaKindTv)).Exist(ctx)
	if err != nil {
		return nil, false, err
	}
	if !valid {
		return nil, false, ErrTVFollowTarget
	}
	row, err := tx.Catalog.Follow.Query().Where(follow.EntityIDEQ(entityID), follow.SlotDefinitionIDEQ(slotID)).Only(ctx)
	if err == nil {
		if row.Admission != policy.Admission || row.Monitor != policy.Monitor || row.SearchOnAdd != policy.SearchOnAdd {
			return nil, false, catalogrow.ErrTVFollowConflict
		}
		return row, false, nil
	}
	if !ent.IsNotFound(err) {
		return nil, false, err
	}
	// Ent returns the supplied timestamps on insert. Use the precision both engines persist.
	now := time.Now().UTC().Truncate(time.Microsecond)
	row, err = tx.Catalog.Follow.Create().SetCreatedAt(now).SetUpdatedAt(now).
		SetEntityID(entityID).SetSlotDefinitionID(slotID).SetAdmission(policy.Admission).
		SetMonitor(policy.Monitor).SetSearchOnAdd(policy.SearchOnAdd).Save(ctx)
	return row, err == nil, err
}
