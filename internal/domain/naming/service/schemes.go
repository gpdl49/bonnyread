package service

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingscheme"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const (
	BuiltinMovieSchemeID = "builtin:movie"
	BuiltinTVSchemeID    = "builtin:tv"
)

func BuiltinMovieScheme() NamingScheme {
	return NamingScheme{
		Id: BuiltinMovieSchemeID, Kind: Movie, Name: "Built-in", Builtin: true, Version: 1,
		Templates: NamingTemplates{ContainerFolder: naming.BuiltInMovieTemplate, File: naming.BuiltInMovieTemplate},
		Options:   NamingOptions{Rename: true, ColonMode: NamingOptionsColonModeSmart, IllegalMode: NamingOptionsIllegalModeReplace},
	}
}

func BuiltinTVScheme() NamingScheme {
	templates := naming.BuiltInTVTemplates
	season, specials := "Season {season}", "Specials"
	return NamingScheme{
		Id: BuiltinTVSchemeID, Kind: NamingSchemeKindTV, Name: "Built-in", Builtin: true, Version: 1,
		Templates: NamingTemplates{
			ContainerFolder: templates.ContainerFolder, File: templates.FileStandard,
			FileDaily: &templates.FileDaily, FileAnime: &templates.FileAnime, SeasonFolder: &season, SpecialsFolder: &specials,
		},
		Options: NamingOptions{Rename: true, ColonMode: NamingOptionsColonModeSmart, IllegalMode: NamingOptionsIllegalModeReplace},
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

func BuiltinScheme(kind namingscheme.Kind) NamingScheme {
	if kind == namingscheme.KindTv {
		return BuiltinTVScheme()
	}
	return BuiltinMovieScheme()
}

func (svc *Service) ListNamingSchemes(ctx context.Context, kind string) (NamingSchemes, error) {
	stored, err := namingKind(kind)
	if err != nil {
		return NamingSchemes{}, err
	}
	rows, err := svc.store.Catalog.NamingScheme.Query().Where(namingscheme.KindEQ(stored)).
		Order(ent.Asc(namingscheme.FieldName)).All(ctx)
	if err != nil {
		return NamingSchemes{}, err
	}
	schemes := make([]NamingScheme, 1, 1+len(rows))
	schemes[0] = BuiltinScheme(stored)
	for _, row := range rows {
		schemes = append(schemes, NamingSchemeResource(row))
	}
	return NamingSchemes{Schemes: schemes}, nil
}

func (svc *Service) CreateScheme(ctx context.Context, input NamingSchemeInput, source *model.NamingPresetSource) (NamingScheme, error) {
	var result NamingScheme
	kind, err := namingKind(string(value(input.Kind)))
	if err != nil {
		return result, err
	}
	err = svc.store.Transact(ctx, func(tx *store.Tx) error {
		if err := ValidateSchemeWrite(kind, input); err != nil {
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
			return NamingWriteError(err)
		}
		result = NamingSchemeResource(row)
		return PublishNaming(ctx, tx, SchemeCreated, result)
	})
	return result, err
}

func (svc *Service) GetNamingScheme(ctx context.Context, id string) (NamingScheme, error) {
	return GetNamingScheme(ctx, svc.store.Catalog, id)
}

func GetNamingScheme(ctx context.Context, catalog *ent.Client, id string) (NamingScheme, error) {
	switch id {
	case BuiltinMovieSchemeID:
		return BuiltinMovieScheme(), nil
	case BuiltinTVSchemeID:
		return BuiltinTVScheme(), nil
	}
	row, err := catalog.NamingScheme.Get(ctx, id)
	if ent.IsNotFound(err) {
		return NamingScheme{}, problem(http.StatusNotFound, "not_found", "Naming scheme not found.")
	}
	if err != nil {
		return NamingScheme{}, err
	}
	return NamingSchemeResource(row), nil
}

func (svc *Service) ReplaceNamingScheme(ctx context.Context, id, ifMatch string, input NamingSchemeInput) (NamingScheme, error) {
	if id == BuiltinMovieSchemeID || id == BuiltinTVSchemeID {
		return NamingScheme{}, builtinNamingWrite()
	}
	var result NamingScheme
	err := svc.store.Transact(ctx, func(tx *store.Tx) error {
		current, err := GetNamingScheme(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if ifMatch != strconv.Quote(strconv.Itoa(current.Version)) {
			return staleNamingScheme()
		}
		kind := namingscheme.Kind(current.Kind)
		if input.Kind != nil && string(*input.Kind) != string(kind) {
			return problem(http.StatusUnprocessableEntity, "validation_failed", "A naming scheme's kind cannot change.")
		}
		if err := ValidateSchemeWrite(kind, input); err != nil {
			return err
		}
		row, err := tx.Catalog.NamingScheme.UpdateOneID(id).Where(namingscheme.VersionEQ(current.Version)).
			SetName(input.Name).SetTemplates(namingStoredTemplates(input.Templates)).SetOptions(namingStoredOptions(input.Options)).
			AddVersion(1).SetUpdatedAt(time.Now().UTC()).Save(ctx)
		if ent.IsNotFound(err) {
			return staleNamingScheme()
		}
		if err != nil {
			return NamingWriteError(err)
		}
		result = NamingSchemeResource(row)
		return PublishNaming(ctx, tx, SchemeUpdated, result)
	})
	return result, err
}

func (svc *Service) DeleteNamingScheme(ctx context.Context, id string) error {
	if id == BuiltinMovieSchemeID || id == BuiltinTVSchemeID {
		return builtinNamingWrite()
	}
	return svc.store.Transact(ctx, func(tx *store.Tx) error {
		scheme, err := GetNamingScheme(ctx, tx.Catalog, id)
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
		return PublishNaming(ctx, tx, SchemeDeleted, scheme)
	})
}

func builtinNamingWrite() error {
	return problem(http.StatusMethodNotAllowed, "method_not_allowed", "The built-in naming scheme is read-only.")
}

func staleNamingScheme() error {
	return problem(http.StatusPreconditionFailed, "precondition_failed", "If-Match does not match the current naming scheme version.")
}

func NamingWriteError(err error) error {
	if ent.IsConstraintError(err) {
		return problem(http.StatusConflict, "conflict", "A naming scheme of this kind with this name already exists.")
	}
	return err
}

func ValidateSchemeWrite(kind namingscheme.Kind, input NamingSchemeInput) error {
	issues := NamingIssues(kind, input.Templates, input.Options)
	if HasNamingErrors(issues) {
		return &Problem{
			Status: http.StatusUnprocessableEntity, Code: "invalid_naming_scheme",
			Detail: "Correct the naming templates or options before saving.", Issues: issues,
		}
	}
	return nil
}

type namingFieldIssues struct {
	name   NamingIssueField
	issues []naming.Issue
}

// NamingIssues validates templates and options for a kind. Movie schemes
// reject the TV-only fields; TV schemes validate them with the TV token set
// when present (empty ones select the built-in templates).
func NamingIssues(kind namingscheme.Kind, templates NamingTemplates, options NamingOptions) []NamingIssue {
	issues := []NamingIssue{}
	tvOnly := []struct {
		name  NamingIssueField
		value *string
		slot  naming.Slot
	}{
		{SeasonFolder, templates.SeasonFolder, naming.SlotSubFolderSeason},
		{SpecialsFolder, templates.SpecialsFolder, naming.SlotSubFolderSpecials},
		{FileDaily, templates.FileDaily, naming.SlotFileDaily},
		{FileAnime, templates.FileAnime, naming.SlotFileAnime},
	}
	var fields []namingFieldIssues
	if kind == namingscheme.KindTv {
		fields = append(fields,
			namingFieldIssues{ContainerFolder, naming.ValidateTV(templates.ContainerFolder, naming.SlotContainerFolder)},
			namingFieldIssues{File, naming.ValidateTV(templates.File, naming.SlotFileStandard)})
		for _, field := range tvOnly {
			if value(field.value) != "" {
				fields = append(fields, namingFieldIssues{field.name, naming.ValidateTV(*field.value, field.slot)})
			}
		}
	} else {
		fields = append(fields,
			namingFieldIssues{ContainerFolder, naming.Validate(templates.ContainerFolder, naming.SlotContainerFolder)},
			namingFieldIssues{File, naming.Validate(templates.File, naming.SlotFile)})
		for _, field := range tvOnly {
			if value(field.value) != "" {
				fields = append(fields, namingFieldIssues{field.name, []naming.Issue{{Code: naming.CodeUnknownSlot, Severity: naming.SeverityError}}})
			}
		}
		if options.RangeStyle != nil {
			fields = append(fields, namingFieldIssues{Options, []naming.Issue{{Code: naming.CodeUnknownRangeStyle, Severity: naming.SeverityError}}})
		}
	}
	fields = append(fields, namingFieldIssues{Options, naming.ValidateOptions(RendererOptions(options))})
	for _, field := range fields {
		for _, issue := range field.issues {
			issues = append(issues, NamingIssue{Field: &field.name, Code: string(issue.Code), Severity: NamingIssueSeverity(issue.Severity)})
		}
	}
	return issues
}

func HasNamingErrors(issues []NamingIssue) bool {
	return slices.ContainsFunc(issues, func(issue NamingIssue) bool { return issue.Severity == Error })
}

func NamingSchemeResource(row *ent.NamingScheme) NamingScheme {
	scheme := NamingScheme{
		Id: row.ID, Kind: NamingSchemeKind(row.Kind), Name: row.Name, Version: row.Version,
		Templates: NamingTemplatesResource(row.Templates), CreatedAt: &row.CreatedAt, UpdatedAt: &row.UpdatedAt,
		Options: NamingOptions{
			Rename: row.Options.Rename, ColonMode: NamingOptionsColonMode(row.Options.ColonMode),
			IllegalMode: NamingOptionsIllegalMode(row.Options.IllegalMode),
		},
	}
	if row.Options.ColonCustom != "" {
		scheme.Options.ColonCustom = &row.Options.ColonCustom
	}
	if row.Options.RangeStyle != "" {
		style := NamingOptionsRangeStyle(row.Options.RangeStyle)
		scheme.Options.RangeStyle = &style
	}
	if source := row.SourcePreset; source != nil {
		scheme.SourcePreset = &NamingPresetSource{Source: NamingPresetSourceSource(source.Source)}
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

func namingStoredOptions(options NamingOptions) model.NamingOptions {
	result := model.NamingOptions{Rename: options.Rename, ColonMode: string(options.ColonMode), IllegalMode: string(options.IllegalMode)}
	if options.ColonCustom != nil {
		result.ColonCustom = *options.ColonCustom
	}
	if options.RangeStyle != nil {
		result.RangeStyle = string(*options.RangeStyle)
	}
	return result
}

func namingStoredTemplates(templates NamingTemplates) model.NamingTemplates {
	return model.NamingTemplates{
		ContainerFolder: templates.ContainerFolder, File: templates.File,
		SeasonFolder: value(templates.SeasonFolder), SpecialsFolder: value(templates.SpecialsFolder),
		FileDaily: value(templates.FileDaily), FileAnime: value(templates.FileAnime),
	}
}

func NamingTemplatesResource(templates model.NamingTemplates) NamingTemplates {
	optional := func(value string) *string {
		if value == "" {
			return nil
		}
		return &value
	}
	return NamingTemplates{
		ContainerFolder: templates.ContainerFolder, File: templates.File,
		SeasonFolder: optional(templates.SeasonFolder), SpecialsFolder: optional(templates.SpecialsFolder),
		FileDaily: optional(templates.FileDaily), FileAnime: optional(templates.FileAnime),
	}
}

func RendererOptions(options NamingOptions) naming.Options {
	result := naming.Options{Colon: naming.ColonMode(options.ColonMode), Illegal: naming.IllegalMode(options.IllegalMode)}
	if options.ColonCustom != nil {
		result.CustomColon = *options.ColonCustom
	}
	if options.RangeStyle != nil {
		result.RangeStyle = naming.RangeStyle(*options.RangeStyle)
	}
	return result
}

// TVSchemeTemplates returns the renderer templates of a TV scheme, with the
// built-in daily, anime and series folder templates where it has none.
func TVSchemeTemplates(scheme NamingScheme) naming.TVTemplates {
	return naming.TVTemplates{
		ContainerFolder: scheme.Templates.ContainerFolder, FileStandard: scheme.Templates.File,
		SeasonFolder: value(scheme.Templates.SeasonFolder), SpecialsFolder: value(scheme.Templates.SpecialsFolder),
		FileDaily: value(scheme.Templates.FileDaily), FileAnime: value(scheme.Templates.FileAnime),
	}.WithBuiltIn()
}

// ResolveTVScheme returns the effective TV naming scheme of a TitleSlot
// (DOM-044): the TitleSlot's override, else its root folder's default, else
// the built-in TV scheme. Slot definitions carry no naming default in this
// catalog, so that level is empty. It reads with the caller's client (use the
// Tx client inside a transaction) and uses the slot's loaded root edge when
// present. A stored scheme of another kind is refused.
func ResolveTVScheme(ctx context.Context, catalog *ent.Client, titleSlot *ent.TitleSlot) (NamingScheme, error) {
	id := titleSlot.NamingSchemeID
	if id == nil {
		root := titleSlot.Edges.RootFolder
		if root == nil {
			var err error
			if root, err = catalog.RootFolder.Get(ctx, titleSlot.RootFolderID); err != nil {
				return NamingScheme{}, err
			}
		}
		id = root.DefaultNamingSchemeID
	}
	if id == nil {
		return BuiltinTVScheme(), nil
	}
	scheme, err := GetNamingScheme(ctx, catalog, *id)
	if err != nil {
		return NamingScheme{}, err
	}
	if scheme.Kind != NamingSchemeKindTV {
		return NamingScheme{}, fmt.Errorf("naming scheme %s is not a TV scheme", scheme.Id)
	}
	return scheme, nil
}

// ResolveMovieScheme reads the default movie root using the caller's
// transaction. This catalog has only the root and built-in levels of DOM-044.
func ResolveMovieScheme(ctx context.Context, tx *store.Tx) (NamingScheme, error) {
	root, err := libraryroots.DefaultMovieRoot(ctx, tx.Catalog)
	if ent.IsNotFound(err) {
		return BuiltinMovieScheme(), nil
	}
	if err != nil {
		return NamingScheme{}, err
	}
	return MovieRootScheme(ctx, tx.Catalog, root)
}

func MovieRootScheme(ctx context.Context, catalog *ent.Client, root *ent.RootFolder) (NamingScheme, error) {
	if root.DefaultNamingSchemeID == nil {
		return BuiltinMovieScheme(), nil
	}
	return GetNamingScheme(ctx, catalog, *root.DefaultNamingSchemeID)
}

func namingAssignmentResource(scheme NamingScheme) NamingAssignment {
	result := NamingAssignment{
		Scope: RootFolder, EffectiveSchemeId: scheme.Id, SchemeId: nullable.NewNullNullable[string](),
	}
	if !scheme.Builtin {
		result.SchemeId.Set(scheme.Id)
	}
	return result
}

// AssignmentRoot returns the root whose default a kind's assignment selects:
// the default movie import root, or the TV library root.
func AssignmentRoot(ctx context.Context, catalog *ent.Client, kind namingscheme.Kind) (*ent.RootFolder, error) {
	if kind == namingscheme.KindTv {
		root, err := catalog.RootFolder.Query().Where(rootfolder.IDEQ(libraryroots.TVMonitoringRootID), rootfolder.MediaKindEQ(rootfolder.MediaKindTv)).Only(ctx)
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

func (svc *Service) GetNamingAssignment(ctx context.Context, kind string) (NamingAssignment, error) {
	var result NamingAssignment
	stored, err := namingKind(kind)
	if err != nil {
		return result, err
	}
	if stored == namingscheme.KindTv {
		root, err := svc.store.Catalog.RootFolder.Query().Where(rootfolder.IDEQ(libraryroots.TVMonitoringRootID)).Only(ctx)
		switch {
		case ent.IsNotFound(err):
			return namingAssignmentResource(BuiltinTVScheme()), nil
		case err != nil:
			return result, err
		case root.DefaultNamingSchemeID == nil:
			return namingAssignmentResource(BuiltinTVScheme()), nil
		}
		scheme, err := GetNamingScheme(ctx, svc.store.Catalog, *root.DefaultNamingSchemeID)
		if err != nil {
			return result, err
		}
		return namingAssignmentResource(scheme), nil
	}
	err = svc.store.Transact(ctx, func(tx *store.Tx) error {
		scheme, err := ResolveMovieScheme(ctx, tx)
		if err == nil {
			result = namingAssignmentResource(scheme)
		}
		return err
	})
	return result, err
}

func (svc *Service) SetNamingAssignment(ctx context.Context, kind string, input NamingAssignmentInput) (NamingAssignment, error) {
	var result NamingAssignment
	stored, err := namingKind(kind)
	if err != nil {
		return result, err
	}
	if stored == namingscheme.KindTv {
		// The TV root is reserved; its row is guarded by rootMu like root edits.
		svc.rootWriteLock.Lock()
		defer svc.rootWriteLock.Unlock()
	}
	err = svc.store.Transact(ctx, func(tx *store.Tx) error {
		if !input.SchemeId.IsSpecified() {
			return problem(http.StatusUnprocessableEntity, "validation_failed", "A stored scheme ID or null is required.")
		}
		root, err := AssignmentRoot(ctx, tx.Catalog, stored)
		if err != nil {
			return err
		}
		id, err := libraryroots.RootSchemeID(ctx, tx.Catalog, stored, input.SchemeId, nil)
		if err != nil {
			return err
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
		scheme := BuiltinScheme(stored)
		if id != nil {
			if scheme, err = GetNamingScheme(ctx, tx.Catalog, *id); err != nil {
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
		return PublishNaming(ctx, tx, AssignmentUpdated, scheme)
	})
	return result, err
}

func PublishNaming(ctx context.Context, tx *store.Tx, kind NamingEventType, scheme NamingScheme) error {
	return tx.Publish(ctx, "naming", string(kind), NamingEvent{Type: kind, SchemeId: scheme.Id, Version: scheme.Version})
}
