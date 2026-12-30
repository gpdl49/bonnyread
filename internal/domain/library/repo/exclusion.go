package repo

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/library"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/exclusion"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/follow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// ErrExclusionInvalid wraps a validation failure of an exclusion.
var ErrExclusionInvalid = errors.New("invalid exclusion")

// ErrExclusionExists means that the key already has an exclusion.
var ErrExclusionExists = errors.New("an exclusion for this key already exists")

// ErrTitleInUse means that download history or an in-flight grab still
// references the Title's slots, so it cannot be removed yet.
var ErrTitleInUse = errors.New("downloads still reference this title")

// ExclusionInput keys an exclusion by exactly one of Ref, EntityID or ItemID
// (DOM-097).
type ExclusionInput struct {
	Ref       *library.ExternalRef
	EntityID  int64
	ItemID    int64
	AppliesTo exclusion.AppliesTo
	Reason    exclusion.Reason
	Note      string
	CreatedBy string
}

// CreateExclusion validates and stores an exclusion.
func CreateExclusion(ctx context.Context, tx *store.Tx, in ExclusionInput) (*ent.Exclusion, error) {
	keys := 0
	for _, set := range []bool{in.Ref != nil, in.EntityID > 0, in.ItemID > 0} {
		if set {
			keys++
		}
	}
	if keys != 1 || in.EntityID < 0 || in.ItemID < 0 {
		return nil, fmt.Errorf("%w: key it by exactly one external reference, entity or item", ErrExclusionInvalid)
	}
	if in.Reason == "" {
		in.Reason = exclusion.ReasonManual
	}
	if err := exclusion.AppliesToValidator(in.AppliesTo); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrExclusionInvalid, err)
	}
	if err := exclusion.ReasonValidator(in.Reason); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrExclusionInvalid, err)
	}
	in.Note = strings.TrimSpace(in.Note)
	if len(in.Note) > 1024 {
		return nil, fmt.Errorf("%w: note must be at most 1024 characters", ErrExclusionInvalid)
	}
	existing, err := exclusionFor(ctx, tx, in)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return existing, ErrExclusionExists
	}
	create := tx.Catalog.Exclusion.Create().SetAppliesTo(in.AppliesTo).SetReason(in.Reason)
	switch {
	case in.Ref != nil:
		if err := library.ValidateExternalRef(*in.Ref); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrExclusionInvalid, err)
		}
		create.SetProvider(in.Ref.Provider).SetNamespace(in.Ref.Namespace).SetValue(in.Ref.Value)
	case in.EntityID > 0:
		if _, err := tx.Catalog.Entity.Get(ctx, in.EntityID); err != nil {
			return nil, err
		}
		create.SetEntityID(in.EntityID)
	default:
		if _, err := tx.Catalog.Item.Get(ctx, in.ItemID); err != nil {
			return nil, err
		}
		create.SetItemID(in.ItemID)
	}
	if in.Note != "" {
		create.SetNote(in.Note)
	}
	if in.CreatedBy != "" {
		create.SetCreatedBy(in.CreatedBy)
	}
	return create.Save(ctx)
}

func exclusionFor(ctx context.Context, tx *store.Tx, in ExclusionInput) (*ent.Exclusion, error) {
	var where predicate.Exclusion
	switch {
	case in.Ref != nil:
		where = exclusion.And(exclusion.ProviderEQ(in.Ref.Provider), exclusion.NamespaceEQ(in.Ref.Namespace), exclusion.ValueEQ(in.Ref.Value))
	case in.EntityID > 0:
		where = exclusion.EntityIDEQ(in.EntityID)
	default:
		where = exclusion.ItemIDEQ(in.ItemID)
	}
	row, err := tx.Catalog.Exclusion.Query().Where(where).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	return row, err
}

// lineage returns the node and its catalog ancestors: an item's container
// and the container's parents, or an entity's parents.
func lineage(ctx context.Context, tx *store.Tx, entityID, itemID int64) (entities, items []int64, err error) {
	if itemID > 0 {
		items = append(items, itemID)
		row, err := tx.Catalog.Item.Get(ctx, itemID)
		if err != nil {
			return nil, nil, err
		}
		if row.ContainerID != nil {
			entityID = *row.ContainerID
		}
	}
	for depth := 0; entityID > 0 && depth < 8; depth++ {
		entities = append(entities, entityID)
		row, err := tx.Catalog.Entity.Get(ctx, entityID)
		if err != nil {
			return nil, nil, err
		}
		entityID = 0
		if row.ParentID != nil {
			entityID = *row.ParentID
		}
	}
	return entities, items, nil
}

// Excluded reports whether an exclusion blocks adding the node for purpose
// (AppliesToAutoAdds for follows and lists, AppliesToUserRequests for
// requests). It matches exclusions on the node, on its containers, on their
// active external ids and on refs (DOM-078, DOM-097). Exclusions are
// predicates: nothing is materialised per item.
func Excluded(ctx context.Context, tx *store.Tx, entityID, itemID int64, refs []library.ExternalRef, purpose library.AppliesTo) (bool, error) {
	scopes := []exclusion.AppliesTo{exclusion.AppliesToBoth}
	switch purpose {
	case library.AppliesToAutoAdds:
		scopes = append(scopes, exclusion.AppliesToAutoAdds)
	case library.AppliesToUserRequests:
		scopes = append(scopes, exclusion.AppliesToUserRequests)
	default:
		return false, fmt.Errorf("exclusion purpose %q", purpose)
	}
	entities, items, err := lineage(ctx, tx, entityID, itemID)
	if err != nil {
		return false, err
	}
	nodes := []predicate.Exclusion{}
	if len(entities) > 0 {
		nodes = append(nodes, exclusion.EntityIDIn(entities...))
	}
	if len(items) > 0 {
		nodes = append(nodes, exclusion.ItemIDIn(items...))
	}
	ids, err := tx.Catalog.ExternalID.Query().Where(externalid.StateEQ(externalid.StateActive),
		externalid.Or(externalid.EntityIDIn(entities...), externalid.ItemIDIn(items...))).All(ctx)
	if err != nil {
		return false, err
	}
	for _, id := range ids {
		refs = append(refs, library.ExternalRef{Provider: id.Provider, Namespace: id.Namespace, Value: id.Value})
	}
	for _, ref := range refs {
		nodes = append(nodes, exclusion.And(exclusion.ProviderEQ(ref.Provider), exclusion.NamespaceEQ(ref.Namespace), exclusion.ValueEQ(ref.Value)))
	}
	if len(nodes) == 0 {
		return false, nil
	}
	return tx.Catalog.Exclusion.Query().Where(exclusion.AppliesToIn(scopes...), exclusion.Or(nodes...)).Exist(ctx)
}

// RemoveTitleOptions are the user's choices when removing a Title (DOM-055).
type RemoveTitleOptions struct {
	// KeepFiles keeps the Title’s files as unmapped files.
	KeepFiles bool
	// FilesRetired certifies that the journal has retired all present files.
	FilesRetired    bool
	DisposeDownload func(context.Context, *store.Tx, *ent.Download) error
	CancelJobs      func(context.Context, *store.Tx, []string, *int64, []int64) error
	// Exclude adds Exclusion(reason=removed_with_exclusion) on the Title's
	// node with AppliesTo (default both), or widens an existing one.
	Exclude   bool
	AppliesTo exclusion.AppliesTo
	// Actor withdraws the Title's active user requests.
	Actor  string
	Reason exclusion.Reason
	Now    time.Time
}

// titleInUse names, as SQL over Title id ?, the references that keep a
// Title's slots: download history and grabs are RESTRICT foreign keys.
const titleInUse = `SELECT 1 FROM title_slots ts WHERE ts.title_id = ? AND (
	EXISTS (SELECT 1 FROM tv_pack_downloads g WHERE g.title_slot_id = ts.id)
	OR EXISTS (SELECT 1 FROM item_slots s WHERE s.title_slot_id = ts.id AND
		EXISTS (SELECT 1 FROM download_targets d WHERE d.item_slot_id = s.id)))`

// RemoveTitle removes a Title (DOM-055): it deletes its TitleSlots,
// ItemSlots, Follows and non-request Intents, withdraws its user requests,
// keeps its files as unmapped files (FileLinks removed, TitleSlot cleared),
// and optionally adds an exclusion. In-flight import journals must settle first.
func RemoveTitle(ctx context.Context, tx *store.Tx, titleID int64, opts RemoveTitleOptions) error {
	if !opts.KeepFiles && !opts.FilesRetired {
		return ErrFileDeletionUnsupported
	}
	owner, err := tx.Catalog.Title.Get(ctx, titleID)
	if err != nil {
		return err
	}
	if opts.Actor == "" {
		var used int
		err = tx.SQL.QueryRowContext(ctx, store.Bind(tx.IsPostgres(), "SELECT count(*) FROM ("+titleInUse+") AS used"), titleID).Scan(&used)
		if err != nil {
			return err
		}
		if used > 0 {
			return ErrTitleInUse
		}
	}
	entities := []int64{}
	if owner.EntityID != nil {
		children, err := tx.Catalog.Entity.Query().Where(entity.ParentIDEQ(*owner.EntityID)).IDs(ctx)
		if err != nil {
			return err
		}
		entities = append(append(entities, *owner.EntityID), children...)
	}
	// User requests on the Title, its seasons or episodes are withdrawn.
	requests, err := activeTitleRequests(ctx, tx, owner)
	if err != nil {
		return err
	}
	for _, id := range requests {
		if opts.Actor == "" {
			return errors.New("withdrawing the title's user requests needs an actor")
		}
		if err := tx.Catalog.Intent.UpdateOneID(id).SetStatus(intent.StatusWithdrawn).SetWithdrawnBy(opts.Actor).
			SetWithdrawnAt(opts.Now.UTC()).SetWithdrawalReason("This title was removed from the library.").
			ClearTitleID().ClearAvailabilityNotified().Exec(ctx); err != nil {
			return err
		}
	}
	slots, err := tx.Catalog.TitleSlot.Query().Where(titleslot.TitleIDEQ(titleID)).All(ctx)
	if err != nil {
		return err
	}
	placementIDs := make([]int64, 0, len(slots))
	slotIDs := make([]string, 0, len(slots))
	for _, ts := range slots {
		slotIDs = append(slotIDs, ts.SlotDefinitionID)
		placementIDs = append(placementIDs, ts.ID)
	}
	if len(entities) > 0 {
		if _, err := tx.Catalog.Follow.Delete().Where(follow.EntityIDIn(entities...)).Exec(ctx); err != nil {
			return err
		}
	}
	if _, err := tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(), `DELETE FROM intents AS r WHERE r.origin <> 'user_request'
		AND EXISTS (SELECT 1 FROM titles t WHERE t.id = ? AND `+catalogrow.IntentTargetsTitle+`)`), titleID); err != nil {
		return err
	}
	// Historical requests retain their catalogue subject even when an older
	// writer also gave them a library Title pointer.
	if err := tx.Catalog.Intent.Update().Where(intent.TitleIDEQ(titleID), intent.OriginEQ(intent.OriginUserRequest)).ClearTitleID().Exec(ctx); err != nil {
		return err
	}
	if err := clearTitleAcquisition(ctx, tx, owner, entities, placementIDs, opts); err != nil {
		return err
	}
	// Cascades: TitleSlots → ItemSlots → FileLinks; files keep their rows
	// with title_slot_id cleared (unmapped, DOM-057).
	if err := tx.Catalog.Title.DeleteOneID(titleID).Exec(ctx); err != nil {
		return err
	}
	if opts.Exclude {
		reason := opts.Reason
		if reason == "" {
			reason = exclusion.ReasonRemovedWithExclusion
		}
		scope := opts.AppliesTo
		if scope == "" {
			scope = exclusion.AppliesToBoth
		}
		in := ExclusionInput{AppliesTo: scope, Reason: reason, CreatedBy: opts.Actor}
		if owner.EntityID != nil {
			in.EntityID = *owner.EntityID
		} else if owner.ItemID != nil {
			in.ItemID = *owner.ItemID
		}
		row, err := CreateExclusion(ctx, tx, in)
		if errors.Is(err, ErrExclusionExists) {
			err = nil
			if row.AppliesTo != scope {
				err = row.Update().SetAppliesTo(exclusion.AppliesToBoth).Exec(ctx)
			}
		}
		if err != nil {
			return err
		}
	}
	return tx.Publish(ctx, "library", "title.removed", map[string]any{
		"type": "title.removed", "title": titleID, "slots": slotIDs, "files_kept": opts.KeepFiles, "excluded": opts.Exclude,
	})
}

// activeTitleRequests returns pending and approved user requests whose
// target lies under the Title.
func activeTitleRequests(ctx context.Context, tx *store.Tx, owner *ent.Title) ([]int64, error) {
	rows, err := tx.SQL.QueryContext(ctx, store.Bind(tx.IsPostgres(), `SELECT r.id FROM intents r, titles t
		WHERE t.id = ? AND r.origin = 'user_request' AND r.status IN ('pending','approved') AND `+catalogrow.IntentTargetsTitle), owner.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
