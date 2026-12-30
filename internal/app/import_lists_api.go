package app

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	librarylists "github.com/gpdl49/bonnyread/internal/domain/library/lists"

	libraryrepo "github.com/gpdl49/bonnyread/internal/domain/library/repo"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/library"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/exclusion"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importlist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

var _ httpapi.ImportListBackend = (*App)(nil)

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

func importListInput(in gen.ImportListInput) libraryrepo.ImportListInput {
	out := libraryrepo.ImportListInput{Name: strings.TrimSpace(in.Name), Provider: in.Provider, MediaKind: string(in.MediaKind),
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

func (app *App) importListManagement() *librarylists.Management {
	return librarylists.NewManagement(app.store, app.auditTransact)
}

func (app *App) ListImportLists(ctx context.Context) ([]gen.ImportList, error) {
	rows, err := app.importListManagement().ListImportLists(ctx)
	out := make([]gen.ImportList, 0, len(rows))
	for _, row := range rows {
		out = append(out, importListResource(row))
	}
	return out, err
}

func (app *App) GetImportList(ctx context.Context, id int64) (gen.ImportList, error) {
	row, err := app.importListManagement().GetImportList(ctx, id)
	if err != nil {
		return gen.ImportList{}, httpapi.ImportListProblem(err)
	}
	return importListResource(row), nil
}

func (app *App) CreateImportList(ctx context.Context, in gen.ImportListInput) (out gen.ImportList, err error) {
	row, err := app.importListManagement().CreateImportList(ctx, importListInput(in))
	if row != nil {
		out = importListResource(row)
	}
	return out, httpapi.ImportListProblem(err)
}

func (app *App) ReplaceImportList(ctx context.Context, id int64, in gen.ImportListInput) (out gen.ImportList, err error) {
	row, err := app.importListManagement().ReplaceImportList(ctx, id, importListInput(in))
	if row != nil {
		out = importListResource(row)
	}
	return out, httpapi.ImportListProblem(err)
}

func (app *App) DeleteImportList(ctx context.Context, id int64) error {
	return httpapi.ImportListProblem(app.importListManagement().DeleteImportList(ctx, id))
}

func (app *App) QueueImportListSync(ctx context.Context) (gen.ImportListSyncQueued, error) {
	id, err := app.importListManagement().QueueImportListSync(ctx)
	return gen.ImportListSyncQueued{JobId: id}, err
}

func (app *App) ListImportListIntents(ctx context.Context, params gen.ListImportListIntentsParams) ([]gen.Intent, error) {
	rows, err := app.importListManagement().ListImportListIntents(ctx, librarylists.IntentFilter{
		ImportListId: params.ImportListId, Limit: params.Limit, Status: (*intent.Status)(params.Status),
	})
	out := make([]gen.Intent, 0, len(rows))
	for _, row := range rows {
		out = append(out, intentResource(row))
	}
	return out, err
}

func (app *App) DecideImportListIntent(ctx context.Context, id int64, approve bool, reason string) (out gen.Intent, err error) {
	row, err := app.importListManagement().DecideImportListIntent(ctx, id, approve, reason, requestPrincipal(ctx).UserID)
	if row != nil {
		out = intentResource(row)
	}
	return out, httpapi.ImportListProblem(err)
}

func (app *App) ListExclusions(ctx context.Context) ([]gen.Exclusion, error) {
	rows, err := app.importListManagement().ListExclusions(ctx)
	out := make([]gen.Exclusion, 0, len(rows))
	for _, row := range rows {
		out = append(out, exclusionResource(row))
	}
	return out, err
}

func (app *App) CreateExclusion(ctx context.Context, in gen.ExclusionInput) (out gen.Exclusion, err error) {
	input := libraryrepo.ExclusionInput{AppliesTo: exclusion.AppliesTo(in.AppliesTo), CreatedBy: requestPrincipal(ctx).UserID}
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
	row, err := app.importListManagement().CreateExclusion(ctx, input)
	if row != nil {
		out = exclusionResource(row)
	}
	return out, httpapi.ImportListProblem(err)
}

func (app *App) DeleteExclusion(ctx context.Context, id int64) error {
	return httpapi.ImportListProblem(app.importListManagement().DeleteExclusion(ctx, id))
}

func (app *App) ListTitlesWithoutIntent(ctx context.Context) ([]gen.LibraryTitleRef, error) {
	rows, err := app.importListManagement().ListTitlesWithoutIntent(ctx, func(ctx context.Context) func(context.Context, *ent.Client, *ent.Title) (bool, error) {
		scope := access.ScopeFilter(requestPrincipal(ctx), "library:read")
		return func(ctx context.Context, catalog *ent.Client, row *ent.Title) (bool, error) {
			target, err := titleTarget(ctx, catalog, row)
			if err != nil {
				return false, err
			}
			return scope.Contains(target), nil
		}
	})
	if rows == nil {
		return nil, err
	}
	out := make([]gen.LibraryTitleRef, 0, len(rows))
	for _, row := range rows {
		out = append(out, titleRef(row))
	}
	return out, err
}

// RemoveLibraryTitle removes a Title (DOM-055), keeping its files as
// unmapped files, and optionally excludes its node.
func (app *App) RemoveLibraryTitle(ctx context.Context, id int64, params gen.RemoveLibraryTitleParams) error {
	opts := libraryrepo.RemoveTitleOptions{KeepFiles: params.DeleteFiles == nil || !*params.DeleteFiles,
		Actor: requestPrincipal(ctx).UserID, Now: time.Now(), DisposeDownload: app.disposeRemovedTitleDownload}
	if params.Exclude != nil {
		opts.Exclude, opts.AppliesTo = true, exclusion.AppliesTo(*params.Exclude)
	}
	err := app.importListManagement().RemoveLibraryTitle(ctx, id, opts, app.SuppressWatch, func(ctx context.Context, catalog *ent.Client, row *ent.Title) error {
		target, err := titleTarget(ctx, catalog, row)
		if err != nil {
			return err
		}
		return authorizeTarget(ctx, "library:delete", target)
	})
	return app.recordScopeDenied(ctx, httpapi.LibraryDeletionProblem(httpapi.ImportListProblem(err)))
}
