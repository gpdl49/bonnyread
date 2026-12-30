package app

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/library"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/exclusion"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importlist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

var _ httpapi.ImportListBackend = (*App)(nil)

// importListProblem maps store errors of the import-list area to problems.
func importListProblem(err error, detail string) error {
	switch {
	case err == nil:
		return nil
	case ent.IsNotFound(err):
		return problem(http.StatusNotFound, "not_found", detail)
	case errors.Is(err, store.ErrImportListInvalid):
		return problem(http.StatusUnprocessableEntity, "import_list_invalid", err.Error())
	case errors.Is(err, store.ErrExclusionInvalid):
		return problem(http.StatusUnprocessableEntity, "exclusion_invalid", err.Error())
	case errors.Is(err, store.ErrExclusionExists):
		return problem(http.StatusConflict, "exclusion_exists", "An exclusion with this key already exists.")
	case errors.Is(err, store.ErrIntentStateConflict), errors.Is(err, library.ErrTransition):
		return problem(http.StatusConflict, "intent_state_conflict", "The intent is no longer pending.")
	case errors.Is(err, store.ErrFileDeletionUnsupported):
		return problem(http.StatusConflict, "file_deletion_unsupported", "Removing files from disk is not supported yet; keep the files.")
	case errors.Is(err, store.ErrTitleInUse):
		return problem(http.StatusConflict, "title_in_use", "Downloads or pack grabs still reference this title.")
	case ent.IsConstraintError(err):
		return problem(http.StatusConflict, "conflict", "The change conflicts with an existing row.")
	}
	return err
}

func (app *App) ListImportListProviders(context.Context) ([]gen.ImportListProvider, error) {
	names := library.ListProviderNames()
	out := make([]gen.ImportListProvider, 0, len(names))
	for _, name := range names {
		kinds, watchlist, _ := library.ListProviderInfo(name)
		out = append(out, gen.ImportListProvider{Name: name, Kinds: kinds, Watchlist: watchlist,
			Available: library.ListProviderAvailable(name)})
	}
	return out, nil
}

func importListResource(row *ent.ImportList) gen.ImportList {
	out := gen.ImportList{Id: row.ID, Name: row.Name, Provider: row.Provider, MediaKind: gen.ImportListMediaKind(row.MediaKind),
		Settings: row.Settings, Enabled: row.Enabled, SyncIntervalSeconds: row.SyncIntervalS,
		SlotTemplates: make([]gen.ImportListSlotTemplate, 0, len(row.SlotTemplates)), Preset: gen.ImportListPreset(row.Preset),
		SearchOnFulfil: row.SearchOnFulfil, Approval: gen.ImportListApproval(row.Approval),
		Retraction: gen.ImportListRetraction(row.Retraction), Tags: row.Tags, LastFetchEntries: row.LastFetchEntries,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		OwnerId: nullable.NewNullNullable[string](), LastFetchAt: nullable.NewNullNullable[time.Time](),
		LastFetchOk: nullable.NewNullNullable[bool](), LastFetchError: nullable.NewNullNullable[string]()}
	if out.Settings == nil {
		out.Settings = map[string]any{}
	}
	if out.Tags == nil {
		out.Tags = []string{}
	}
	for _, t := range row.SlotTemplates {
		item := gen.ImportListSlotTemplate{SlotDefinitionId: t.SlotDefinitionID, QualityProfileId: t.QualityProfileID,
			RootFolderId: t.RootFolderID}
		out.SlotTemplates = append(out.SlotTemplates, item)
	}
	if row.OwnerID != nil {
		out.OwnerId.Set(*row.OwnerID)
	}
	if row.LastFetchAt != nil {
		out.LastFetchAt.Set(*row.LastFetchAt)
		out.LastFetchOk.Set(row.LastFetchOk)
	}
	if row.LastFetchError != nil {
		out.LastFetchError.Set(*row.LastFetchError)
	}
	return out
}

func importListInput(in gen.ImportListInput) store.ImportListInput {
	out := store.ImportListInput{Name: strings.TrimSpace(in.Name), Provider: in.Provider, MediaKind: string(in.MediaKind),
		Settings: map[string]any{}, Enabled: true, SyncIntervalS: 86400, Preset: importlist.PresetAll,
		Approval: importlist.ApprovalAuto, Retraction: importlist.RetractionNone}
	if in.Settings != nil {
		out.Settings = *in.Settings
	}
	if in.Enabled != nil {
		out.Enabled = *in.Enabled
	}
	if in.SyncIntervalSeconds != nil {
		out.SyncIntervalS = *in.SyncIntervalSeconds
	}
	if in.SlotTemplates != nil {
		for _, t := range *in.SlotTemplates {
			tpl := model.ImportListSlotTemplate{SlotDefinitionID: t.SlotDefinitionId, QualityProfileID: t.QualityProfileId,
				RootFolderID: t.RootFolderId}
			out.SlotTemplates = append(out.SlotTemplates, tpl)
		}
	}
	if in.Preset != nil {
		out.Preset = importlist.Preset(*in.Preset)
	}
	if in.SearchOnFulfil != nil {
		out.SearchOnFulfil = *in.SearchOnFulfil
	}
	if in.Approval != nil {
		out.Approval = importlist.Approval(*in.Approval)
	}
	if in.Retraction != nil {
		out.Retraction = importlist.Retraction(*in.Retraction)
	}
	if in.Tags != nil {
		out.Tags = *in.Tags
	}
	if in.OwnerId != nil {
		out.OwnerID = in.OwnerId.String()
	}
	return out
}

func (app *App) ListImportLists(ctx context.Context) ([]gen.ImportList, error) {
	rows, err := app.store.Catalog.ImportList.Query().Order(ent.Asc(importlist.FieldName)).All(ctx)
	out := make([]gen.ImportList, 0, len(rows))
	for _, row := range rows {
		out = append(out, importListResource(row))
	}
	return out, err
}

func (app *App) GetImportList(ctx context.Context, id int64) (gen.ImportList, error) {
	row, err := app.store.Catalog.ImportList.Get(ctx, id)
	if err != nil {
		return gen.ImportList{}, importListProblem(err, "Import list not found.")
	}
	return importListResource(row), nil
}

func (app *App) CreateImportList(ctx context.Context, in gen.ImportListInput) (out gen.ImportList, err error) {
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.CreateImportList(ctx, importListInput(in))
		if err != nil {
			return importListProblem(err, "")
		}
		out = importListResource(row)
		return audit.Record(identity.AuditRecord{Action: "import_list.created", Outcome: auditevent.OutcomeOk,
			TargetType: "import_list", TargetID: strconv.FormatInt(row.ID, 10), TargetName: row.Name})
	})
	return out, err
}

func (app *App) ReplaceImportList(ctx context.Context, id int64, in gen.ImportListInput) (out gen.ImportList, err error) {
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.UpdateImportList(ctx, id, importListInput(in))
		if err != nil {
			return importListProblem(err, "Import list not found.")
		}
		out = importListResource(row)
		return audit.Record(identity.AuditRecord{Action: "import_list.updated", Outcome: auditevent.OutcomeOk,
			TargetType: "import_list", TargetID: strconv.FormatInt(row.ID, 10), TargetName: row.Name})
	})
	return out, err
}

func (app *App) DeleteImportList(ctx context.Context, id int64) error {
	return app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.ImportList.Get(ctx, id)
		if err != nil {
			return importListProblem(err, "Import list not found.")
		}
		if err := tx.DeleteImportList(ctx, id, time.Now()); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: "import_list.deleted", Outcome: auditevent.OutcomeOk,
			TargetType: "import_list", TargetID: strconv.FormatInt(id, 10), TargetName: row.Name})
	})
}

func (app *App) QueueImportListSync(ctx context.Context) (out gen.ImportListSyncQueued, err error) {
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		res, err := app.store.Queue.InsertTx(ctx, tx.SQL, importListSyncArgs{Force: true}, nil)
		if err != nil {
			return err
		}
		out.JobId = res.Job.ID
		return nil
	})
	return out, err
}

func intentResource(row *ent.Intent) gen.Intent {
	out := gen.Intent{Id: row.ID, Origin: gen.IntentOrigin(row.Origin), Status: gen.IntentStatus(row.Status),
		TargetKey: row.TargetKey, SlotDefinitionId: row.SlotDefinitionID, CreatedAt: row.CreatedAt,
		Preset: nullable.NewNullNullable[string](), ImportListId: nullable.NewNullNullable[int64](),
		ListEntryRef: nullable.NewNullNullable[string](), TitleId: nullable.NewNullNullable[int64](),
		RequestedBy: nullable.NewNullNullable[string](), DecidedBy: nullable.NewNullNullable[string](),
		DeclineReason: nullable.NewNullNullable[string](), DecidedAt: nullable.NewNullNullable[time.Time](),
		WithdrawnAt: nullable.NewNullNullable[time.Time](), FulfilledAt: nullable.NewNullNullable[time.Time]()}
	if row.Preset != nil {
		out.Preset.Set(string(*row.Preset))
	}
	setNullable(&out.ImportListId, row.ImportListID)
	setNullable(&out.ListEntryRef, row.ListEntryRef)
	setNullable(&out.TitleId, row.TitleID)
	setNullable(&out.RequestedBy, row.RequestedBy)
	setNullable(&out.DecidedBy, row.DecidedBy)
	setNullable(&out.DeclineReason, row.DeclineReason)
	setNullable(&out.DecidedAt, row.DecidedAt)
	setNullable(&out.WithdrawnAt, row.WithdrawnAt)
	setNullable(&out.FulfilledAt, row.FulfilledAt)
	return out
}

func setNullable[T any](dst *nullable.Nullable[T], v *T) {
	if v != nil {
		dst.Set(*v)
	}
}

var listIntentOrigins = []intent.Origin{intent.OriginImportList, intent.OriginWatchlist}

func (app *App) ListImportListIntents(ctx context.Context, params gen.ListImportListIntentsParams) ([]gen.Intent, error) {
	limit := 100
	if params.Limit != nil {
		limit = *params.Limit
	}
	q := app.store.Catalog.Intent.Query().Where(intent.OriginIn(listIntentOrigins...)).
		Order(ent.Desc(intent.FieldCreatedAt), ent.Desc(intent.FieldID)).Limit(limit)
	if params.Status != nil {
		q.Where(intent.StatusEQ(intent.Status(*params.Status)))
	}
	if params.ImportListId != nil {
		q.Where(intent.ImportListIDEQ(*params.ImportListId))
	}
	rows, err := q.All(ctx)
	out := make([]gen.Intent, 0, len(rows))
	for _, row := range rows {
		out = append(out, intentResource(row))
	}
	return out, err
}

// DecideImportListIntent approves or declines a pending list intent
// (OPN-041). An approved intent is fulfilled by the next sync; an excluded
// target cannot be approved.
func (app *App) DecideImportListIntent(ctx context.Context, id int64, approve bool, reason string) (out gen.Intent, err error) {
	actor := requestPrincipal(ctx).UserID
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.Intent.Query().Where(intent.IDEQ(id), intent.OriginIn(listIntentOrigins...)).Only(ctx)
		if err != nil {
			return importListProblem(err, "Import-list intent not found.")
		}
		to, action := library.StatusDeclined, "import_list.intent_declined"
		if approve {
			to, action, reason = library.StatusApproved, "import_list.intent_approved", ""
			var refs []library.ExternalRef
			if row.ListEntryRef != nil {
				if ref, err := library.ParseExternalRef(*row.ListEntryRef); err == nil {
					refs = append(refs, ref)
				}
			}
			excluded, err := tx.Excluded(ctx, derefID(row.EntityID), derefID(row.ItemID), refs, library.AppliesToAutoAdds)
			if err != nil {
				return err
			}
			if excluded {
				return problem(http.StatusConflict, "intent_excluded", "An exclusion blocks automatic adds of this target.")
			}
		}
		if err := tx.TransitionIntent(ctx, id, library.Status(row.Status), to, actor, strings.TrimSpace(reason), time.Now()); err != nil {
			return importListProblem(err, "")
		}
		if row, err = tx.Catalog.Intent.Get(ctx, id); err != nil {
			return err
		}
		out = intentResource(row)
		return audit.Record(identity.AuditRecord{Action: action, Outcome: auditevent.OutcomeOk, TargetType: "intent", TargetID: strconv.FormatInt(id, 10)})
	})
	return out, err
}

func exclusionResource(row *ent.Exclusion) gen.Exclusion {
	out := gen.Exclusion{Id: row.ID, AppliesTo: gen.ExclusionAppliesTo(row.AppliesTo), Reason: gen.ExclusionReason(row.Reason),
		CreatedAt: row.CreatedAt, ExternalRef: nullable.NewNullNullable[string](), EntityId: nullable.NewNullNullable[int64](),
		ItemId: nullable.NewNullNullable[int64](), Note: nullable.NewNullNullable[string](), CreatedBy: nullable.NewNullNullable[string]()}
	if row.Provider != nil && row.Namespace != nil && row.Value != nil {
		out.ExternalRef.Set(library.ExternalRef{Provider: *row.Provider, Namespace: *row.Namespace, Value: *row.Value}.String())
	}
	setNullable(&out.EntityId, row.EntityID)
	setNullable(&out.ItemId, row.ItemID)
	setNullable(&out.Note, row.Note)
	setNullable(&out.CreatedBy, row.CreatedBy)
	return out
}

func (app *App) ListExclusions(ctx context.Context) ([]gen.Exclusion, error) {
	rows, err := app.store.Catalog.Exclusion.Query().Order(ent.Desc(exclusion.FieldCreatedAt), ent.Desc(exclusion.FieldID)).All(ctx)
	out := make([]gen.Exclusion, 0, len(rows))
	for _, row := range rows {
		out = append(out, exclusionResource(row))
	}
	return out, err
}

func (app *App) CreateExclusion(ctx context.Context, in gen.ExclusionInput) (out gen.Exclusion, err error) {
	input := store.ExclusionInput{AppliesTo: exclusion.AppliesTo(in.AppliesTo), CreatedBy: requestPrincipal(ctx).UserID}
	if in.ExternalRef != nil {
		ref, err := library.ParseExternalRef(*in.ExternalRef)
		if err != nil {
			return out, problem(http.StatusUnprocessableEntity, "exclusion_invalid", err.Error())
		}
		input.Ref = &ref
	}
	if in.EntityId != nil {
		input.EntityID = *in.EntityId
	}
	if in.ItemId != nil {
		input.ItemID = *in.ItemId
	}
	if in.Note != nil {
		input.Note = *in.Note
	}
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.CreateExclusion(ctx, input)
		if ent.IsNotFound(err) {
			return problem(http.StatusUnprocessableEntity, "exclusion_invalid", "The catalog node does not exist.")
		}
		if err != nil {
			return importListProblem(err, "")
		}
		out = exclusionResource(row)
		return audit.Record(identity.AuditRecord{Action: "exclusion.created", Outcome: auditevent.OutcomeOk,
			TargetType: "exclusion", TargetID: strconv.FormatInt(row.ID, 10)})
	})
	return out, err
}

func (app *App) DeleteExclusion(ctx context.Context, id int64) error {
	return app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if err := tx.Catalog.Exclusion.DeleteOneID(id).Exec(ctx); err != nil {
			return importListProblem(err, "Exclusion not found.")
		}
		return audit.Record(identity.AuditRecord{Action: "exclusion.deleted", Outcome: auditevent.OutcomeOk,
			TargetType: "exclusion", TargetID: strconv.FormatInt(id, 10)})
	})
}

// titleTarget is the scope target of a Title: its media kind and the library
// groups of its slots' RootFolders (IAM-064).
func titleTarget(ctx context.Context, client *ent.Client, row *ent.Title) (access.Target, error) {
	roots, err := client.TitleSlot.Query().Where(titleslot.TitleIDEQ(row.ID)).Select(titleslot.FieldRootFolderID).Strings(ctx)
	if err != nil {
		return access.Target{}, err
	}
	slices.Sort(roots)
	groups, err := identity.RootLibraryGroups(ctx, client, slices.Compact(roots))
	return access.Target{Kind: string(row.MediaKind), LibraryGroups: groups}, err
}

func titleRef(row *ent.Title) gen.LibraryTitleRef {
	out := gen.LibraryTitleRef{TitleId: row.ID, Kind: string(row.Kind), MediaKind: string(row.MediaKind),
		EntityId: nullable.NewNullNullable[int64](), ItemId: nullable.NewNullNullable[int64]()}
	setNullable(&out.EntityId, row.EntityID)
	setNullable(&out.ItemId, row.ItemID)
	return out
}

func (app *App) ListTitlesWithoutIntent(ctx context.Context) ([]gen.LibraryTitleRef, error) {
	ids, err := app.store.TitlesWithoutActiveIntent(ctx)
	if err != nil || len(ids) == 0 {
		return []gen.LibraryTitleRef{}, err
	}
	rows, err := app.store.Catalog.Title.Query().Where(title.IDIn(ids...)).Order(ent.Asc(title.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	scope := access.ScopeFilter(requestPrincipal(ctx), "library:read")
	out := make([]gen.LibraryTitleRef, 0, len(rows))
	for _, row := range rows {
		target, err := titleTarget(ctx, app.store.Catalog, row)
		if err != nil {
			return nil, err
		}
		if scope.Contains(target) {
			out = append(out, titleRef(row))
		}
	}
	return out, nil
}

// RemoveLibraryTitle removes a Title (DOM-055), keeping its files as
// unmapped files, and optionally excludes its node.
func (app *App) RemoveLibraryTitle(ctx context.Context, id int64, params gen.RemoveLibraryTitleParams) error {
	opts := store.RemoveTitleOptions{KeepFiles: params.DeleteFiles == nil || !*params.DeleteFiles,
		Actor: requestPrincipal(ctx).UserID, Now: time.Now()}
	if params.Exclude != nil {
		opts.Exclude, opts.AppliesTo = true, exclusion.AppliesTo(*params.Exclude)
	}
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.Title.Get(ctx, id)
		if err != nil {
			return importListProblem(err, "Title not found.")
		}
		target, err := titleTarget(ctx, tx.Catalog, row)
		if err != nil {
			return err
		}
		if err := authorizeTarget(ctx, "library:delete", target); err != nil {
			return err
		}
		if err := tx.RemoveTitle(ctx, id, opts); err != nil {
			return importListProblem(err, "Title not found.")
		}
		return audit.Record(identity.AuditRecord{Action: "library.title_removed", Outcome: auditevent.OutcomeOk,
			TargetType: "title", TargetID: strconv.FormatInt(id, 10), Diff: map[string]any{"exclude": params.Exclude != nil}})
	})
	return app.recordScopeDenied(ctx, err)
}

func derefID(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}
