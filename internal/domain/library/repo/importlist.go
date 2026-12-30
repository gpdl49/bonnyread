package repo

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/domain/library"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importlist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// ErrImportListInvalid wraps a validation failure of an import list.
var ErrImportListInvalid = errors.New("invalid import list")

// ErrFileDeletionUnsupported means that removing files from disk is not
// available yet: a Title can only be removed with its files kept as unmapped
// files (DOM-055), and lists cannot use remove_delete_files (DOM-094).
var ErrFileDeletionUnsupported = errors.New("removing files from disk is not supported yet")

// importListKinds are the media kinds lists can target in P1 (TV and movies).
var importListKinds = []string{"tv", "movie"}

// ImportListInput is a list's configuration (DOM-096).
type ImportListInput struct {
	Name           string
	Provider       string
	MediaKind      string
	Settings       map[string]any
	Enabled        bool
	SyncIntervalS  int
	SlotTemplates  []model.ImportListSlotTemplate
	Preset         importlist.Preset
	SearchOnFulfil bool
	Approval       importlist.Approval
	Retraction     importlist.Retraction
	Tags           []string
	OwnerID        string
}

func invalidList(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrImportListInvalid, fmt.Sprintf(format, args...))
}

// MinImportListIntervalS is the shortest sync interval: one hour.
const MinImportListIntervalS = 3600

func validateImportList(ctx context.Context, tx *store.Tx, in *ImportListInput) error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 128 {
		return invalidList("name must be 1 to 128 characters")
	}
	provider, err := library.ListProviderFor(in.Provider)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrImportListInvalid, err)
	}
	if !slices.Contains(importListKinds, in.MediaKind) || !slices.Contains(provider.Kinds(), in.MediaKind) {
		return invalidList("provider %s cannot list %s titles in this phase", in.Provider, in.MediaKind)
	}
	if err := provider.Validate(in.Settings); err != nil {
		return fmt.Errorf("%w: %w", ErrImportListInvalid, err)
	}
	if in.SyncIntervalS == 0 {
		in.SyncIntervalS = 86400
	}
	if in.SyncIntervalS < MinImportListIntervalS {
		return invalidList("sync interval must be at least %d seconds", MinImportListIntervalS)
	}
	if len(in.SlotTemplates) == 0 {
		return invalidList("at least one slot template is required")
	}
	seen := map[string]bool{}
	for _, tpl := range in.SlotTemplates {
		if seen[tpl.SlotDefinitionID] {
			return invalidList("slot %s appears twice", tpl.SlotDefinitionID)
		}
		seen[tpl.SlotDefinitionID] = true
		slot, err := tx.Catalog.SlotDefinition.Get(ctx, tpl.SlotDefinitionID)
		if ent.IsNotFound(err) || err == nil && string(slot.MediaKind) != in.MediaKind {
			return invalidList("slot %s is not a %s slot", tpl.SlotDefinitionID, in.MediaKind)
		}
		if err != nil {
			return err
		}
		if tpl.QualityProfileID != nil {
			profile, err := tx.Catalog.QualityProfile.Get(ctx, *tpl.QualityProfileID)
			if ent.IsNotFound(err) || err == nil && string(profile.MediaKind) != in.MediaKind {
				return invalidList("quality profile %d is not a %s profile", *tpl.QualityProfileID, in.MediaKind)
			}
			if err != nil {
				return err
			}
		}
		if tpl.RootFolderID != nil {
			root, err := tx.Catalog.RootFolder.Get(ctx, *tpl.RootFolderID)
			if ent.IsNotFound(err) || err == nil && string(root.MediaKind) != in.MediaKind {
				return invalidList("root folder %s is not a %s root", *tpl.RootFolderID, in.MediaKind)
			}
			if err != nil {
				return err
			}
		}
	}
	if in.Preset == "" {
		in.Preset = importlist.PresetAll
	}
	if err := importlist.PresetValidator(in.Preset); err != nil {
		return invalidList("%v", err)
	}
	if in.Approval == "" {
		in.Approval = importlist.ApprovalAuto
	}
	if err := importlist.ApprovalValidator(in.Approval); err != nil {
		return invalidList("%v", err)
	}
	if in.Retraction == "" {
		in.Retraction = importlist.RetractionNone
	}
	if err := importlist.RetractionValidator(in.Retraction); err != nil {
		return invalidList("%v", err)
	}
	if in.Retraction == importlist.RetractionRemoveDeleteFiles {
		return fmt.Errorf("%w: %w", ErrImportListInvalid, ErrFileDeletionUnsupported)
	}
	if provider.Watchlist() != (in.OwnerID != "") {
		return invalidList("watchlist providers, and only they, need an owner")
	}
	tags := make([]string, 0, len(in.Tags))
	for _, tag := range in.Tags {
		if tag = strings.TrimSpace(tag); tag != "" && !slices.ContainsFunc(tags, func(t string) bool { return strings.EqualFold(t, tag) }) {
			tags = append(tags, tag)
		}
	}
	in.Tags = tags
	return nil
}

// CreateImportList validates and stores a list.
func CreateImportList(ctx context.Context, tx *store.Tx, in ImportListInput) (*ent.ImportList, error) {
	if err := validateImportList(ctx, tx, &in); err != nil {
		return nil, err
	}
	create := tx.Catalog.ImportList.Create().SetName(in.Name).SetProvider(in.Provider).SetMediaKind(importlist.MediaKind(in.MediaKind)).
		SetSettings(in.Settings).SetEnabled(in.Enabled).SetSyncIntervalS(in.SyncIntervalS).SetSlotTemplates(in.SlotTemplates).
		SetPreset(in.Preset).SetSearchOnFulfil(in.SearchOnFulfil).SetApproval(in.Approval).SetRetraction(in.Retraction).SetTags(in.Tags)
	if in.OwnerID != "" {
		create.SetOwnerID(in.OwnerID)
	}
	return create.Save(ctx)
}

// UpdateImportList replaces a list's configuration. Provider, media kind and
// owner are immutable.
func UpdateImportList(ctx context.Context, tx *store.Tx, id int64, in ImportListInput) (*ent.ImportList, error) {
	current, err := tx.Catalog.ImportList.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	owner := ""
	if current.OwnerID != nil {
		owner = *current.OwnerID
	}
	if in.Provider != current.Provider || in.MediaKind != string(current.MediaKind) || in.OwnerID != owner {
		return nil, invalidList("provider, media kind and owner cannot change")
	}
	if err := validateImportList(ctx, tx, &in); err != nil {
		return nil, err
	}
	return current.Update().SetName(in.Name).SetSettings(in.Settings).SetEnabled(in.Enabled).SetSyncIntervalS(in.SyncIntervalS).
		SetSlotTemplates(in.SlotTemplates).SetPreset(in.Preset).SetSearchOnFulfil(in.SearchOnFulfil).SetApproval(in.Approval).
		SetRetraction(in.Retraction).SetTags(in.Tags).Save(ctx)
}

// DeleteImportList withdraws the list's active intents and deletes it. Its
// intents stay as withdrawn history without a list; no retraction runs.
func DeleteImportList(ctx context.Context, tx *store.Tx, id int64, now time.Time) error {
	now = now.UTC().Truncate(time.Microsecond)
	if _, err := tx.Catalog.Intent.Update().Where(intent.ImportListIDEQ(id), intent.StatusIn(intent.StatusPending, intent.StatusApproved)).
		SetStatus(intent.StatusWithdrawn).SetWithdrawnAt(now).SetUpdatedAt(now).Save(ctx); err != nil {
		return err
	}
	return tx.Catalog.ImportList.DeleteOneID(id).Exec(ctx)
}

// RecordImportListFetch stores a list's sync status (DOM-096).
func RecordImportListFetch(ctx context.Context, tx *store.Tx, id int64, fetchErr error, entries int, now time.Time) error {
	update := tx.Catalog.ImportList.UpdateOneID(id).SetLastFetchAt(now.UTC().Truncate(time.Microsecond)).SetLastFetchOk(fetchErr == nil)
	if fetchErr != nil {
		msg := fetchErr.Error()
		if len(msg) > 512 {
			msg = msg[:512]
		}
		update.SetLastFetchError(msg)
	} else {
		update.ClearLastFetchError().SetLastFetchEntries(entries)
	}
	return update.Exec(ctx)
}

// ResolveExternalRef finds the catalog node a known external id names. It
// returns zeros when the catalog does not know it.
func ResolveExternalRef(ctx context.Context, tx *store.Tx, ref library.ExternalRef) (entityID, itemID int64, err error) {
	row, err := tx.Catalog.ExternalID.Query().Where(catalogrow.ExternalIdentity(ref.Provider, ref.Namespace, ref.Value)).Only(ctx)
	if ent.IsNotFound(err) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	if row.EntityID != nil {
		return *row.EntityID, 0, nil
	}
	if row.ItemID != nil {
		return 0, *row.ItemID, nil
	}
	return 0, 0, nil
}

// titleOf returns the Title whose layout root is the node, or nil.
func titleOf(ctx context.Context, tx *store.Tx, entityID, itemID int64) (*ent.Title, error) {
	q := tx.Catalog.Title.Query()
	if entityID > 0 {
		q.Where(title.EntityIDEQ(entityID))
	} else {
		q.Where(title.ItemIDEQ(itemID))
	}
	row, err := q.Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	return row, err
}

// ListSyncCounts summarises one list's applied fetch.
type ListSyncCounts struct {
	Entries, Intents, Unresolved, Excluded int
}

// ApplyImportListEntries creates or re-activates one intent per entry and
// slot template (DOM-069, Flow 4.6 step 1). New authoritative references get
// a catalogue stub. Entries with an auto_adds exclusion are skipped
// (DOM-097). It returns the approved intents that still need fulfilment.
func ApplyImportListEntries(ctx context.Context, tx *store.Tx, list *ent.ImportList, entries []library.ListEntry, now time.Time) (ListSyncCounts, []*ent.Intent, error) {
	counts := ListSyncCounts{Entries: len(entries)}
	var pending []*ent.Intent
	origin, owner := model.OriginImportList, ""
	if list.OwnerID != nil {
		origin, owner = model.OriginWatchlist, *list.OwnerID
	}
	for _, entry := range entries {
		entityID, itemID, err := ResolveExternalRef(ctx, tx, entry.Ref)
		if err != nil {
			return counts, nil, err
		}
		excluded, err := Excluded(ctx, tx, entityID, itemID, []library.ExternalRef{entry.Ref}, library.AppliesToAutoAdds)
		if err != nil {
			return counts, nil, err
		}
		if excluded {
			counts.Excluded++
			continue
		}
		if entityID == 0 && itemID == 0 {
			entityID, itemID, err = metadatarepo.EnsureAuthorityStub(ctx, tx, string(list.MediaKind), entry.Ref.Provider,
				entry.Ref.Namespace, entry.Ref.Value, entry.Title, now)
			if err != nil {
				return counts, nil, err
			}
			if entityID == 0 && itemID == 0 {
				counts.Unresolved++
				continue
			}
		}
		owned, err := titleOf(ctx, tx, entityID, itemID)
		if err != nil {
			return counts, nil, err
		}
		preset := intent.Preset(list.Preset)
		for _, tpl := range list.SlotTemplates {
			in := catalogrow.IntentInput{Origin: origin, EntityID: entityID, ItemID: itemID, SlotDefinitionID: tpl.SlotDefinitionID,
				RequestedBy: owner, Preset: &preset, SearchOnFulfil: list.SearchOnFulfil, ImportListID: list.ID,
				ListEntryRef: entry.Ref.String(), ManualApproval: list.Approval == importlist.ApprovalManual, Now: now,
				Overrides: model.IntentOverrides{QualityProfileID: tpl.QualityProfileID, RootFolderID: tpl.RootFolderID, Tags: list.Tags}}
			if owned != nil {
				in.TitleID = owned.ID
			}
			row, _, err := catalogrow.EnsureIntent(ctx, tx.Catalog, in)
			if err != nil {
				return counts, nil, err
			}
			counts.Intents++
			if row.Status == intent.StatusApproved && row.FulfilledAt == nil {
				pending = append(pending, row)
			}
		}
	}
	return counts, pending, nil
}

// MarkIntentFulfilled stamps fulfilled_at and the Title on an approved
// intent once its preset and monitoring are applied (DOM-067, DOM-068).
func MarkIntentFulfilled(ctx context.Context, tx *store.Tx, id, titleID int64, now time.Time) error {
	n, err := tx.Catalog.Intent.Update().Where(intent.IDEQ(id), intent.StatusEQ(intent.StatusApproved), intent.FulfilledAtIsNil()).
		SetFulfilledAt(now.UTC().Truncate(time.Microsecond)).SetTitleID(titleID).Save(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrIntentStateConflict
	}
	return nil
}
