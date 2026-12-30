package app

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingscheme"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const (
	builtinMovieSchemeID = "builtin:movie"
	builtinTVSchemeID    = "builtin:tv"
)

var _ httpapi.NamingBackend = (*App)(nil)

func builtinMovieScheme() gen.NamingScheme {
	return gen.NamingScheme{
		Id: builtinMovieSchemeID, Kind: gen.Movie, Name: "Built-in", Builtin: true, Version: 1,
		Templates: gen.NamingTemplates{ContainerFolder: naming.BuiltInMovieTemplate, File: naming.BuiltInMovieTemplate},
		Options:   gen.NamingOptions{Rename: true, ColonMode: gen.NamingOptionsColonModeSmart, IllegalMode: gen.NamingOptionsIllegalModeReplace},
	}
}

func builtinTVScheme() gen.NamingScheme {
	templates := naming.BuiltInTVTemplates
	season, specials := "Season {season}", "Specials"
	return gen.NamingScheme{
		Id: builtinTVSchemeID, Kind: gen.NamingSchemeKindTV, Name: "Built-in", Builtin: true, Version: 1,
		Templates: gen.NamingTemplates{
			ContainerFolder: templates.ContainerFolder, File: templates.FileStandard,
			FileDaily: &templates.FileDaily, FileAnime: &templates.FileAnime, SeasonFolder: &season, SpecialsFolder: &specials,
		},
		Options: gen.NamingOptions{Rename: true, ColonMode: gen.NamingOptionsColonModeSmart, IllegalMode: gen.NamingOptionsIllegalModeReplace},
	}
}

// namingKind maps an API kind to the stored kind; empty means movie.
func namingKind(kind string) (namingscheme.Kind, error) {
	switch kind {
	case "", string(namingscheme.KindMovie):
		return namingscheme.KindMovie, nil
	case string(namingscheme.KindTv):
		return namingscheme.KindTv, nil
	default:
		return "", problem(http.StatusUnprocessableEntity, "validation_failed", "The naming kind must be movie or tv.")
	}
}

func builtinScheme(kind namingscheme.Kind) gen.NamingScheme {
	if kind == namingscheme.KindTv {
		return builtinTVScheme()
	}
	return builtinMovieScheme()
}

func (app *App) ListNamingSchemes(ctx context.Context, kind string) (gen.NamingSchemes, error) {
	stored, err := namingKind(kind)
	if err != nil {
		return gen.NamingSchemes{}, err
	}
	rows, err := app.store.Catalog.NamingScheme.Query().Where(namingscheme.KindEQ(stored)).
		Order(ent.Asc(namingscheme.FieldName)).All(ctx)
	if err != nil {
		return gen.NamingSchemes{}, err
	}
	schemes := make([]gen.NamingScheme, 1, 1+len(rows))
	schemes[0] = builtinScheme(stored)
	for _, row := range rows {
		schemes = append(schemes, namingSchemeResource(row))
	}
	return gen.NamingSchemes{Schemes: schemes}, nil
}

func (app *App) CreateNamingScheme(ctx context.Context, input gen.NamingSchemeInput) (gen.NamingScheme, error) {
	return app.createNamingScheme(ctx, input, nil)
}

func (app *App) createNamingScheme(ctx context.Context, input gen.NamingSchemeInput, source *model.NamingPresetSource) (gen.NamingScheme, error) {
	var result gen.NamingScheme
	kind, err := namingKind(string(valueOf(input.Kind)))
	if err != nil {
		return result, err
	}
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := validateSchemeWrite(kind, input); err != nil {
			return err
		}
		now := time.Now().UTC()
		create := tx.Catalog.NamingScheme.Create().SetID("ns_" + uuid.NewString()).SetKind(kind).
			SetName(input.Name).SetTemplates(namingStoredTemplates(input.Templates)).SetOptions(namingStoredOptions(input.Options)).
			SetCreatedAt(now).SetUpdatedAt(now)
		if source != nil {
			create.SetSourcePreset(source)
		}
		row, err := create.Save(ctx)
		if err != nil {
			return namingWriteError(err)
		}
		result = namingSchemeResource(row)
		return publishNaming(ctx, tx, gen.SchemeCreated, result)
	})
	return result, err
}

func (app *App) GetNamingScheme(ctx context.Context, id string) (gen.NamingScheme, error) {
	return getNamingScheme(ctx, app.store.Catalog, id)
}

func getNamingScheme(ctx context.Context, catalog *ent.Client, id string) (gen.NamingScheme, error) {
	switch id {
	case builtinMovieSchemeID:
		return builtinMovieScheme(), nil
	case builtinTVSchemeID:
		return builtinTVScheme(), nil
	}
	row, err := catalog.NamingScheme.Get(ctx, id)
	if ent.IsNotFound(err) {
		return gen.NamingScheme{}, problem(http.StatusNotFound, "not_found", "Naming scheme not found.")
	}
	if err != nil {
		return gen.NamingScheme{}, err
	}
	return namingSchemeResource(row), nil
}

func (app *App) ReplaceNamingScheme(ctx context.Context, id, ifMatch string, input gen.NamingSchemeInput) (gen.NamingScheme, error) {
	if id == builtinMovieSchemeID || id == builtinTVSchemeID {
		return gen.NamingScheme{}, builtinNamingWrite()
	}
	var result gen.NamingScheme
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		current, err := getNamingScheme(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if ifMatch != httpapi.NamingETag(current.Version) {
			return staleNamingScheme()
		}
		kind := namingscheme.Kind(current.Kind)
		if input.Kind != nil && string(*input.Kind) != string(kind) {
			return problem(http.StatusUnprocessableEntity, "validation_failed", "A naming scheme's kind cannot change.")
		}
		if err := validateSchemeWrite(kind, input); err != nil {
			return err
		}
		row, err := tx.Catalog.NamingScheme.UpdateOneID(id).Where(namingscheme.VersionEQ(current.Version)).
			SetName(input.Name).SetTemplates(namingStoredTemplates(input.Templates)).SetOptions(namingStoredOptions(input.Options)).
			AddVersion(1).SetUpdatedAt(time.Now().UTC()).Save(ctx)
		if ent.IsNotFound(err) {
			return staleNamingScheme()
		}
		if err != nil {
			return namingWriteError(err)
		}
		result = namingSchemeResource(row)
		return publishNaming(ctx, tx, gen.SchemeUpdated, result)
	})
	return result, err
}

func (app *App) DeleteNamingScheme(ctx context.Context, id string) error {
	if id == builtinMovieSchemeID || id == builtinTVSchemeID {
		return builtinNamingWrite()
	}
	return app.store.Transact(ctx, func(tx *store.Tx) error {
		scheme, err := getNamingScheme(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		assigned, err := tx.Catalog.RootFolder.Query().Where(rootfolder.DefaultNamingSchemeIDEQ(id)).Exist(ctx)
		if err != nil {
			return err
		}
		if !assigned {
			assigned, err = tx.Catalog.TitleSlot.Query().Where(titleslot.NamingSchemeIDEQ(id)).Exist(ctx)
			if err != nil {
				return err
			}
		}
		if assigned {
			return problem(http.StatusConflict, "naming_scheme_assigned", "An assigned naming scheme cannot be deleted.")
		}
		if err := tx.Catalog.NamingScheme.DeleteOneID(id).Exec(ctx); err != nil {
			return err
		}
		return publishNaming(ctx, tx, gen.SchemeDeleted, scheme)
	})
}

func builtinNamingWrite() error {
	return problem(http.StatusMethodNotAllowed, "method_not_allowed", "The built-in naming scheme is read-only.")
}

func staleNamingScheme() error {
	return problem(http.StatusPreconditionFailed, "precondition_failed", "If-Match does not match the current naming scheme version.")
}

func namingWriteError(err error) error {
	if ent.IsConstraintError(err) {
		return problem(http.StatusConflict, "conflict", "A naming scheme of this kind with this name already exists.")
	}
	return err
}

func validateSchemeWrite(kind namingscheme.Kind, input gen.NamingSchemeInput) error {
	issues := namingIssues(kind, input.Templates, input.Options)
	if hasNamingErrors(issues) {
		return &httpapi.Problem{
			Status: http.StatusUnprocessableEntity, Code: "invalid_naming_scheme",
			Detail: "Correct the naming templates or options before saving.", Issues: issues,
		}
	}
	return nil
}

type namingFieldIssues struct {
	name   gen.NamingIssueField
	issues []naming.Issue
}

// namingIssues validates templates and options for a kind. Movie schemes
// reject the TV-only fields; TV schemes validate them with the TV token set
// when present (empty ones select the built-in templates).
func namingIssues(kind namingscheme.Kind, templates gen.NamingTemplates, options gen.NamingOptions) []gen.NamingIssue {
	issues := []gen.NamingIssue{}
	tvOnly := []struct {
		name  gen.NamingIssueField
		value *string
		slot  naming.Slot
	}{
		{gen.SeasonFolder, templates.SeasonFolder, naming.SlotSubFolderSeason},
		{gen.SpecialsFolder, templates.SpecialsFolder, naming.SlotSubFolderSpecials},
		{gen.FileDaily, templates.FileDaily, naming.SlotFileDaily},
		{gen.FileAnime, templates.FileAnime, naming.SlotFileAnime},
	}
	var fields []namingFieldIssues
	if kind == namingscheme.KindTv {
		fields = append(fields,
			namingFieldIssues{gen.ContainerFolder, naming.ValidateTV(templates.ContainerFolder, naming.SlotContainerFolder)},
			namingFieldIssues{gen.File, naming.ValidateTV(templates.File, naming.SlotFileStandard)})
		for _, field := range tvOnly {
			if valueOf(field.value) != "" {
				fields = append(fields, namingFieldIssues{field.name, naming.ValidateTV(*field.value, field.slot)})
			}
		}
	} else {
		fields = append(fields,
			namingFieldIssues{gen.ContainerFolder, naming.Validate(templates.ContainerFolder, naming.SlotContainerFolder)},
			namingFieldIssues{gen.File, naming.Validate(templates.File, naming.SlotFile)})
		for _, field := range tvOnly {
			if valueOf(field.value) != "" {
				fields = append(fields, namingFieldIssues{field.name, []naming.Issue{{Code: naming.CodeUnknownSlot, Severity: naming.SeverityError}}})
			}
		}
		if options.RangeStyle != nil {
			fields = append(fields, namingFieldIssues{gen.Options, []naming.Issue{{Code: naming.CodeUnknownRangeStyle, Severity: naming.SeverityError}}})
		}
	}
	fields = append(fields, namingFieldIssues{gen.Options, naming.ValidateOptions(rendererOptions(options))})
	for _, field := range fields {
		for _, issue := range field.issues {
			issues = append(issues, gen.NamingIssue{Field: &field.name, Code: string(issue.Code), Severity: gen.NamingIssueSeverity(issue.Severity)})
		}
	}
	return issues
}

func hasNamingErrors(issues []gen.NamingIssue) bool {
	return slices.ContainsFunc(issues, func(issue gen.NamingIssue) bool { return issue.Severity == gen.Error })
}

func namingSchemeResource(row *ent.NamingScheme) gen.NamingScheme {
	scheme := gen.NamingScheme{
		Id: row.ID, Kind: gen.NamingSchemeKind(row.Kind), Name: row.Name, Version: row.Version,
		Templates: namingTemplatesResource(row.Templates), CreatedAt: &row.CreatedAt, UpdatedAt: &row.UpdatedAt,
		Options: gen.NamingOptions{
			Rename: row.Options.Rename, ColonMode: gen.NamingOptionsColonMode(row.Options.ColonMode),
			IllegalMode: gen.NamingOptionsIllegalMode(row.Options.IllegalMode),
		},
	}
	if row.Options.ColonCustom != "" {
		scheme.Options.ColonCustom = &row.Options.ColonCustom
	}
	if row.Options.RangeStyle != "" {
		style := gen.NamingOptionsRangeStyle(row.Options.RangeStyle)
		scheme.Options.RangeStyle = &style
	}
	if source := row.SourcePreset; source != nil {
		scheme.SourcePreset = &gen.NamingPresetSource{Source: gen.NamingPresetSourceSource(source.Source)}
		if source.OriginHost != "" {
			scheme.SourcePreset.OriginHost = &source.OriginHost
		}
		if source.AppVersion != "" {
			scheme.SourcePreset.AppVersion = &source.AppVersion
		}
		if source.Database != "" {
			scheme.SourcePreset.Database, scheme.SourcePreset.PresetName = &source.Database, &source.PresetName
			scheme.SourcePreset.EntityId = &source.EntityID
		}
		if source.Commit != "" {
			scheme.SourcePreset.Commit = &source.Commit
		}
		if captured, err := time.Parse(time.RFC3339Nano, source.CapturedAt); err == nil {
			scheme.SourcePreset.CapturedAt = &captured
		}
	}
	return scheme
}

func namingStoredOptions(options gen.NamingOptions) model.NamingOptions {
	result := model.NamingOptions{Rename: options.Rename, ColonMode: string(options.ColonMode), IllegalMode: string(options.IllegalMode)}
	if options.ColonCustom != nil {
		result.ColonCustom = *options.ColonCustom
	}
	if options.RangeStyle != nil {
		result.RangeStyle = string(*options.RangeStyle)
	}
	return result
}

func namingStoredTemplates(templates gen.NamingTemplates) model.NamingTemplates {
	return model.NamingTemplates{
		ContainerFolder: templates.ContainerFolder, File: templates.File,
		SeasonFolder: valueOf(templates.SeasonFolder), SpecialsFolder: valueOf(templates.SpecialsFolder),
		FileDaily: valueOf(templates.FileDaily), FileAnime: valueOf(templates.FileAnime),
	}
}

func namingTemplatesResource(templates model.NamingTemplates) gen.NamingTemplates {
	optional := func(value string) *string {
		if value == "" {
			return nil
		}
		return &value
	}
	return gen.NamingTemplates{
		ContainerFolder: templates.ContainerFolder, File: templates.File,
		SeasonFolder: optional(templates.SeasonFolder), SpecialsFolder: optional(templates.SpecialsFolder),
		FileDaily: optional(templates.FileDaily), FileAnime: optional(templates.FileAnime),
	}
}

func rendererOptions(options gen.NamingOptions) naming.Options {
	result := naming.Options{Colon: naming.ColonMode(options.ColonMode), Illegal: naming.IllegalMode(options.IllegalMode)}
	if options.ColonCustom != nil {
		result.CustomColon = *options.ColonCustom
	}
	if options.RangeStyle != nil {
		result.RangeStyle = naming.RangeStyle(*options.RangeStyle)
	}
	return result
}

// tvSchemeTemplates returns the renderer templates of a TV scheme, with the
// built-in daily, anime and series folder templates where it has none.
func tvSchemeTemplates(scheme gen.NamingScheme) naming.TVTemplates {
	return naming.TVTemplates{
		ContainerFolder: scheme.Templates.ContainerFolder, FileStandard: scheme.Templates.File,
		SeasonFolder: valueOf(scheme.Templates.SeasonFolder), SpecialsFolder: valueOf(scheme.Templates.SpecialsFolder),
		FileDaily: valueOf(scheme.Templates.FileDaily), FileAnime: valueOf(scheme.Templates.FileAnime),
	}.WithBuiltIn()
}

// resolveTVScheme returns the effective TV naming scheme of a TitleSlot
// (DOM-044): the TitleSlot's override, else its root folder's default, else
// the built-in TV scheme. Slot definitions carry no naming default in this
// catalog, so that level is empty. It reads with the caller's client (use the
// Tx client inside a transaction) and uses the slot's loaded root edge when
// present. A stored scheme of another kind is refused.
func resolveTVScheme(ctx context.Context, catalog *ent.Client, titleSlot *ent.TitleSlot) (gen.NamingScheme, error) {
	id := titleSlot.NamingSchemeID
	if id == nil {
		root := titleSlot.Edges.RootFolder
		if root == nil {
			var err error
			if root, err = catalog.RootFolder.Get(ctx, titleSlot.RootFolderID); err != nil {
				return gen.NamingScheme{}, err
			}
		}
		id = root.DefaultNamingSchemeID
	}
	if id == nil {
		return builtinTVScheme(), nil
	}
	scheme, err := getNamingScheme(ctx, catalog, *id)
	if err != nil {
		return gen.NamingScheme{}, err
	}
	if scheme.Kind != gen.NamingSchemeKindTV {
		return gen.NamingScheme{}, fmt.Errorf("naming scheme %s is not a TV scheme", scheme.Id)
	}
	return scheme, nil
}

// ResolveMovieScheme reads the default movie root using the caller's
// transaction. This catalog has only the root and built-in levels of DOM-044.
func ResolveMovieScheme(ctx context.Context, tx *store.Tx) (gen.NamingScheme, error) {
	root, err := libraryroots.DefaultMovieRoot(ctx, tx.Catalog)
	if ent.IsNotFound(err) {
		return builtinMovieScheme(), nil
	}
	if err != nil {
		return gen.NamingScheme{}, err
	}
	return movieRootScheme(ctx, tx.Catalog, root)
}

func movieRootScheme(ctx context.Context, catalog *ent.Client, root *ent.RootFolder) (gen.NamingScheme, error) {
	if root.DefaultNamingSchemeID == nil {
		return builtinMovieScheme(), nil
	}
	return getNamingScheme(ctx, catalog, *root.DefaultNamingSchemeID)
}

func namingAssignmentResource(scheme gen.NamingScheme) gen.NamingAssignment {
	result := gen.NamingAssignment{
		Scope: gen.RootFolder, EffectiveSchemeId: scheme.Id, SchemeId: nullable.NewNullNullable[string](),
	}
	if !scheme.Builtin {
		result.SchemeId.Set(scheme.Id)
	}
	return result
}

// assignmentRoot returns the root whose default a kind's assignment selects:
// the default movie import root, or the TV library root.
func assignmentRoot(ctx context.Context, catalog *ent.Client, kind namingscheme.Kind) (*ent.RootFolder, error) {
	if kind == namingscheme.KindTv {
		root, err := catalog.RootFolder.Query().Where(rootfolder.IDEQ(tvMonitoringRootID), rootfolder.MediaKindEQ(rootfolder.MediaKindTv)).Only(ctx)
		if ent.IsNotFound(err) {
			return nil, problem(http.StatusNotFound, "not_found", "No TV library root is configured.")
		}
		return root, err
	}
	root, err := libraryroots.DefaultMovieRoot(ctx, catalog)
	if ent.IsNotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "No default movie import root is configured.")
	}
	return root, err
}

func (app *App) GetNamingAssignment(ctx context.Context, kind string) (gen.NamingAssignment, error) {
	var result gen.NamingAssignment
	stored, err := namingKind(kind)
	if err != nil {
		return result, err
	}
	if stored == namingscheme.KindTv {
		root, err := app.store.Catalog.RootFolder.Query().Where(rootfolder.IDEQ(tvMonitoringRootID)).Only(ctx)
		switch {
		case ent.IsNotFound(err):
			return namingAssignmentResource(builtinTVScheme()), nil
		case err != nil:
			return result, err
		case root.DefaultNamingSchemeID == nil:
			return namingAssignmentResource(builtinTVScheme()), nil
		}
		scheme, err := getNamingScheme(ctx, app.store.Catalog, *root.DefaultNamingSchemeID)
		if err != nil {
			return result, err
		}
		return namingAssignmentResource(scheme), nil
	}
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		scheme, err := ResolveMovieScheme(ctx, tx)
		if err == nil {
			result = namingAssignmentResource(scheme)
		}
		return err
	})
	return result, err
}

func (app *App) SetNamingAssignment(ctx context.Context, kind string, input gen.NamingAssignmentInput) (gen.NamingAssignment, error) {
	var result gen.NamingAssignment
	stored, err := namingKind(kind)
	if err != nil {
		return result, err
	}
	if stored == namingscheme.KindTv {
		// The TV root is reserved; its row is guarded by rootMu like root edits.
		app.rootMu.Lock()
		defer app.rootMu.Unlock()
	}
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		if !input.SchemeId.IsSpecified() {
			return problem(http.StatusUnprocessableEntity, "validation_failed", "A stored scheme ID or null is required.")
		}
		root, err := assignmentRoot(ctx, tx.Catalog, stored)
		if err != nil {
			return err
		}
		id, err := libraryroots.RootSchemeID(ctx, tx.Catalog, stored, input.SchemeId, nil)
		if err != nil {
			return httpapi.RootProblem(err)
		}
		update := root.Update().AddVersion(1)
		if id == nil {
			update.ClearDefaultNamingSchemeID()
		} else {
			update.SetDefaultNamingSchemeID(*id)
		}
		updated, err := update.Save(ctx)
		if err != nil {
			return err
		}
		scheme := builtinScheme(stored)
		if id != nil {
			if scheme, err = getNamingScheme(ctx, tx.Catalog, *id); err != nil {
				return err
			}
		}
		// Root folder events describe movie roots.
		if stored == namingscheme.KindMovie {
			if err := libraryroots.PublishRootFolder(ctx, tx, updated, "updated"); err != nil {
				return err
			}
		}
		result = namingAssignmentResource(scheme)
		return publishNaming(ctx, tx, gen.AssignmentUpdated, scheme)
	})
	return result, err
}

func publishNaming(ctx context.Context, tx *store.Tx, kind gen.NamingEventType, scheme gen.NamingScheme) error {
	return tx.Publish(ctx, "naming", string(kind), gen.NamingEvent{Type: kind, SchemeId: scheme.Id, Version: scheme.Version})
}
