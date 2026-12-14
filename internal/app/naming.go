package app

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/naming"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/namingassignment"
	"github.com/gpdl49/bonnyread/internal/store/ent/namingscheme"
	"github.com/gpdl49/bonnyread/internal/store/model"
)

const (
	builtinMovieSchemeID = "builtin:movie"
	libraryScopeRef      = "library"
)

var _ httpapi.NamingBackend = (*App)(nil)

func builtinMovieScheme() gen.NamingScheme {
	return gen.NamingScheme{
		Id: builtinMovieSchemeID, Kind: gen.Movie, Name: "Built-in", Builtin: true, Version: 1,
		Templates: gen.NamingTemplates{ContainerFolder: naming.BuiltInMovieTemplate, File: naming.BuiltInMovieTemplate},
		Options:   gen.NamingOptions{Rename: true, ColonMode: gen.NamingOptionsColonModeSmart, IllegalMode: gen.NamingOptionsIllegalModeReplace},
	}
}

func (app *App) ListNamingSchemes(ctx context.Context) (gen.NamingSchemes, error) {
	rows, err := app.store.Catalog.NamingScheme.Query().Where(namingscheme.KindEQ(namingscheme.KindMovie)).
		Order(ent.Asc(namingscheme.FieldName)).All(ctx)
	if err != nil {
		return gen.NamingSchemes{}, err
	}
	schemes := make([]gen.NamingScheme, 1, 1+len(rows))
	schemes[0] = builtinMovieScheme()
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
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := validateSchemeWrite(input); err != nil {
			return err
		}
		now := time.Now().UTC()
		create := tx.Catalog.NamingScheme.Create().SetID("ns_" + uuid.NewString()).SetKind(namingscheme.KindMovie).
			SetName(input.Name).SetTemplates(model.NamingTemplates(input.Templates)).SetOptions(namingStoredOptions(input.Options)).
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
	if id == builtinMovieSchemeID {
		return builtinMovieScheme(), nil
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
	if id == builtinMovieSchemeID {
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
		if err := validateSchemeWrite(input); err != nil {
			return err
		}
		row, err := tx.Catalog.NamingScheme.UpdateOneID(id).Where(namingscheme.VersionEQ(current.Version)).
			SetName(input.Name).SetTemplates(model.NamingTemplates(input.Templates)).SetOptions(namingStoredOptions(input.Options)).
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
	if id == builtinMovieSchemeID {
		return builtinNamingWrite()
	}
	return app.store.Transact(ctx, func(tx *store.Tx) error {
		scheme, err := getNamingScheme(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		assigned, err := tx.Catalog.NamingAssignment.Query().Where(namingassignment.SchemeIDEQ(id)).Exist(ctx)
		if err != nil {
			return err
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
		return problem(http.StatusConflict, "conflict", "A movie naming scheme with this name already exists.")
	}
	return err
}

func validateSchemeWrite(input gen.NamingSchemeInput) error {
	issues := namingIssues(input.Templates, input.Options)
	if hasNamingErrors(issues) {
		return &httpapi.Problem{
			Status: http.StatusUnprocessableEntity, Code: "invalid_naming_scheme",
			Detail: "Correct the naming templates or options before saving.", Issues: issues,
		}
	}
	return nil
}

func namingIssues(templates gen.NamingTemplates, options gen.NamingOptions) []gen.NamingIssue {
	issues := []gen.NamingIssue{}
	for _, field := range []struct {
		name   gen.NamingIssueField
		issues []naming.Issue
	}{
		{gen.ContainerFolder, naming.Validate(templates.ContainerFolder, naming.SlotContainerFolder)},
		{gen.File, naming.Validate(templates.File, naming.SlotFile)},
		{gen.Options, naming.ValidateOptions(rendererOptions(options))},
	} {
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
		Templates: gen.NamingTemplates(row.Templates), CreatedAt: &row.CreatedAt, UpdatedAt: &row.UpdatedAt,
		Options: gen.NamingOptions{
			Rename: row.Options.Rename, ColonMode: gen.NamingOptionsColonMode(row.Options.ColonMode),
			IllegalMode: gen.NamingOptionsIllegalMode(row.Options.IllegalMode),
		},
	}
	if row.Options.ColonCustom != "" {
		scheme.Options.ColonCustom = &row.Options.ColonCustom
	}
	if source := row.SourcePreset; source != nil {
		scheme.SourcePreset = &gen.NamingPresetSource{Source: gen.NamingPresetSourceSource(source.Source)}
		if source.OriginHost != "" {
			scheme.SourcePreset.OriginHost = &source.OriginHost
		}
		if source.AppVersion != "" {
			scheme.SourcePreset.AppVersion = &source.AppVersion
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
	return result
}

func rendererOptions(options gen.NamingOptions) naming.Options {
	result := naming.Options{Colon: naming.ColonMode(options.ColonMode), Illegal: naming.IllegalMode(options.IllegalMode)}
	if options.ColonCustom != nil {
		result.CustomColon = *options.ColonCustom
	}
	return result
}

func libraryNamingAssignment(tx *store.Tx) *ent.NamingAssignmentQuery {
	return tx.Catalog.NamingAssignment.Query().Where(
		namingassignment.ScopeEQ(namingassignment.ScopeRootFolder), namingassignment.ScopeRefEQ(libraryScopeRef))
}

// ResolveMovieScheme reads the root override using the caller's transaction.
// This catalog has only the root and built-in levels of DOM-044.
func ResolveMovieScheme(ctx context.Context, tx *store.Tx) (gen.NamingScheme, error) {
	row, err := libraryNamingAssignment(tx).Only(ctx)
	if ent.IsNotFound(err) {
		return builtinMovieScheme(), nil
	}
	if err != nil {
		return gen.NamingScheme{}, err
	}
	return getNamingScheme(ctx, tx.Catalog, row.SchemeID)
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

func (app *App) GetNamingAssignment(ctx context.Context) (gen.NamingAssignment, error) {
	var result gen.NamingAssignment
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		scheme, err := ResolveMovieScheme(ctx, tx)
		if err == nil {
			result = namingAssignmentResource(scheme)
		}
		return err
	})
	return result, err
}

func (app *App) SetNamingAssignment(ctx context.Context, input gen.NamingAssignmentInput) (gen.NamingAssignment, error) {
	var result gen.NamingAssignment
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		if !input.SchemeId.IsSpecified() {
			return problem(http.StatusUnprocessableEntity, "validation_failed", "A stored scheme ID or null is required.")
		}
		row, err := libraryNamingAssignment(tx).Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		scheme := builtinMovieScheme()
		if input.SchemeId.IsNull() {
			if row != nil {
				if err := tx.Catalog.NamingAssignment.DeleteOneID(row.ID).Exec(ctx); err != nil {
					return err
				}
			}
		} else {
			id, err := input.SchemeId.Get()
			if err != nil {
				return err
			}
			selected, err := tx.Catalog.NamingScheme.Get(ctx, id)
			if ent.IsNotFound(err) {
				return problem(http.StatusUnprocessableEntity, "validation_failed", "Select an existing stored movie naming scheme or use null.")
			}
			if err != nil {
				return err
			}
			scheme = namingSchemeResource(selected)
			now := time.Now().UTC()
			if row == nil {
				err = tx.Catalog.NamingAssignment.Create().SetScope(namingassignment.ScopeRootFolder).SetScopeRef(libraryScopeRef).
					SetSchemeID(id).SetUpdatedAt(now).Exec(ctx)
			} else {
				err = tx.Catalog.NamingAssignment.UpdateOneID(row.ID).SetSchemeID(id).SetUpdatedAt(now).Exec(ctx)
			}
			if err != nil {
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
