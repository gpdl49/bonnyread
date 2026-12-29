package app

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/librarygroup"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/librarygroupmember"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

// Library groups are named sets of RootFolders (IAM-063, `media_management`
// in IAM-062). Membership is resolved at each request, so a change applies
// to every assignment naming the group without a principal_version bump.

func validGroupName(name string) error {
	if !utf8.ValidString(name) || strings.TrimSpace(name) != name || name == "" ||
		utf8.RuneCountInString(name) > 64 || strings.ContainsFunc(name, unicode.IsControl) {
		return problem(422, "validation_failed", "A library group name has 1 to 64 characters without surrounding spaces.")
	}
	return nil
}

func libraryGroupBody(g *ent.LibraryGroup, roots []string) (gen.LibraryGroup, error) {
	id, err := uuid.Parse(g.ID)
	if err != nil {
		return gen.LibraryGroup{}, err
	}
	if roots == nil {
		roots = []string{}
	}
	return gen.LibraryGroup{
		Id: openapi_types.UUID(id), Name: g.Name, RootFolderIds: roots, Version: g.Version,
		CreatedAt: g.CreatedAt.UTC(), UpdatedAt: g.UpdatedAt.UTC(),
	}, nil
}

func groupMembers(ctx context.Context, client *ent.Client, ids ...string) (map[string][]string, error) {
	rows, err := client.LibraryGroupMember.Query().Where(librarygroupmember.LibraryGroupIDIn(ids...)).
		Order(ent.Asc(librarygroupmember.FieldRootFolderID)).All(ctx)
	members := make(map[string][]string, len(ids))
	for _, row := range rows {
		members[row.LibraryGroupID] = append(members[row.LibraryGroupID], row.RootFolderID)
	}
	return members, err
}

func loadLibraryGroup(ctx context.Context, client *ent.Client, id string) (*ent.LibraryGroup, error) {
	g, err := client.LibraryGroup.Get(ctx, id)
	if ent.IsNotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "No such library group.")
	}
	return g, err
}

func checkGroupVersion(g *ent.LibraryGroup, tag string) error {
	if tag != httpapi.NamingETag(g.Version) {
		return problem(http.StatusPreconditionFailed, "precondition_failed", "If-Match does not match the current library group version.")
	}
	return nil
}

// checkGroupInput validates the name's uniqueness after folding and that the
// root folders exist.
func checkGroupInput(ctx context.Context, client *ent.Client, input gen.LibraryGroupInput, self string) ([]string, error) {
	if err := validGroupName(input.Name); err != nil {
		return nil, err
	}
	taken, err := client.LibraryGroup.Query().
		Where(librarygroup.NameFoldedEQ(foldUsername(input.Name)), librarygroup.IDNEQ(self)).Exist(ctx)
	if err != nil {
		return nil, err
	}
	if taken {
		return nil, problem(http.StatusConflict, "conflict", "A library group with this name already exists.")
	}
	roots := sortedSet(input.RootFolderIds)
	if len(roots) > 0 {
		found, err := client.RootFolder.Query().Where(rootfolder.IDIn(roots...)).Count(ctx)
		if err != nil {
			return nil, err
		}
		if found != len(roots) {
			return nil, problem(http.StatusUnprocessableEntity, "validation_failed", "Unknown root folder.")
		}
	}
	return roots, nil
}

func setGroupMembers(ctx context.Context, client *ent.Client, id string, roots []string) error {
	if _, err := client.LibraryGroupMember.Delete().Where(librarygroupmember.LibraryGroupIDEQ(id)).Exec(ctx); err != nil {
		return err
	}
	for _, root := range roots {
		if err := client.LibraryGroupMember.Create().SetLibraryGroupID(id).SetRootFolderID(root).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

func groupTarget(g *ent.LibraryGroup) identity.AuditRecord {
	return identity.AuditRecord{TargetType: "library_group", TargetID: g.ID, TargetName: g.Name}
}

// ListLibraryGroups lists groups by folded name.
func (app *App) ListLibraryGroups(ctx context.Context) ([]gen.LibraryGroup, error) {
	groups, err := app.store.Catalog.LibraryGroup.Query().Order(ent.Asc(librarygroup.FieldNameFolded)).All(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(groups))
	for _, g := range groups {
		ids = append(ids, g.ID)
	}
	members, err := groupMembers(ctx, app.store.Catalog, ids...)
	if err != nil {
		return nil, err
	}
	items := make([]gen.LibraryGroup, 0, len(groups))
	for _, g := range groups {
		body, err := libraryGroupBody(g, members[g.ID])
		if err != nil {
			return nil, err
		}
		items = append(items, body)
	}
	return items, nil
}

func (app *App) GetLibraryGroup(ctx context.Context, id string) (gen.LibraryGroup, error) {
	g, err := loadLibraryGroup(ctx, app.store.Catalog, id)
	if err != nil {
		return gen.LibraryGroup{}, err
	}
	members, err := groupMembers(ctx, app.store.Catalog, g.ID)
	if err != nil {
		return gen.LibraryGroup{}, err
	}
	return libraryGroupBody(g, members[g.ID])
}

func (app *App) CreateLibraryGroup(ctx context.Context, input gen.LibraryGroupInput) (gen.LibraryGroup, error) {
	var result gen.LibraryGroup
	err := app.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
		roots, err := checkGroupInput(ctx, tx.Catalog, input, "")
		if err != nil {
			return err
		}
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		g, err := tx.Catalog.LibraryGroup.Create().SetID(id.String()).SetName(input.Name).
			SetNameFolded(foldUsername(input.Name)).SetCreatedAt(now).SetUpdatedAt(now).Save(ctx)
		if ent.IsConstraintError(err) {
			return problem(http.StatusConflict, "conflict", "A library group with this name already exists.")
		}
		if err != nil {
			return err
		}
		if err := setGroupMembers(ctx, tx.Catalog, g.ID, roots); err != nil {
			return err
		}
		record := groupTarget(g)
		record.Action, record.Outcome = "library_group.created", auditevent.OutcomeOk
		record.Diff = map[string]any{"after": map[string]any{"name": g.Name, "rootFolderIds": nonNil(roots)}}
		if err := log.Record(record); err != nil {
			return err
		}
		result, err = libraryGroupBody(g, roots)
		return err
	})
	return result, err
}

func (app *App) ReplaceLibraryGroup(ctx context.Context, id, ifMatch string, input gen.LibraryGroupInput) (gen.LibraryGroup, error) {
	var result gen.LibraryGroup
	err := app.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
		g, err := loadLibraryGroup(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if err := checkGroupVersion(g, ifMatch); err != nil {
			return err
		}
		roots, err := checkGroupInput(ctx, tx.Catalog, input, g.ID)
		if err != nil {
			return err
		}
		members, err := groupMembers(ctx, tx.Catalog, g.ID)
		if err != nil {
			return err
		}
		before := map[string]any{"name": g.Name, "rootFolderIds": nonNil(members[g.ID])}
		updated, err := tx.Catalog.LibraryGroup.UpdateOne(g).SetName(input.Name).SetNameFolded(foldUsername(input.Name)).
			AddVersion(1).SetUpdatedAt(time.Now().UTC()).Save(ctx)
		if ent.IsConstraintError(err) {
			return problem(http.StatusConflict, "conflict", "A library group with this name already exists.")
		}
		if err != nil {
			return err
		}
		if err := setGroupMembers(ctx, tx.Catalog, g.ID, roots); err != nil {
			return err
		}
		record := groupTarget(updated)
		record.Action, record.Outcome = "library_group.updated", auditevent.OutcomeOk
		record.Diff = map[string]any{"before": before, "after": map[string]any{"name": updated.Name, "rootFolderIds": nonNil(roots)}}
		if err := log.Record(record); err != nil {
			return err
		}
		result, err = libraryGroupBody(updated, roots)
		return err
	})
	return result, err
}

// DeleteLibraryGroup refuses a group named by an assignment: dropping the id
// from the assignment could leave it with no groups, which means every
// group.
func (app *App) DeleteLibraryGroup(ctx context.Context, id, ifMatch string) error {
	return app.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
		g, err := loadLibraryGroup(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if err := checkGroupVersion(g, ifMatch); err != nil {
			return err
		}
		assignments, err := tx.Catalog.RoleAssignment.Query().All(ctx)
		if err != nil {
			return err
		}
		for _, row := range assignments {
			if slices.Contains(row.LibraryGroups, g.ID) {
				return problem(http.StatusConflict, "conflict", "A role assignment is scoped to this library group.")
			}
		}
		if err := tx.Catalog.LibraryGroup.DeleteOne(g).Exec(ctx); err != nil {
			return err
		}
		record := groupTarget(g)
		record.Action, record.Outcome = "library_group.deleted", auditevent.OutcomeOk
		return log.Record(record)
	})
}
