package app

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/store/ent/librarygroup"
	"github.com/gpdl49/bonnyread/internal/store/ent/roleassignment"
	"github.com/gpdl49/bonnyread/internal/store/ent/user"
)

var _ httpapi.ScopeBackend = (*App)(nil)

// permissionCacheTTL bounds how long effective permissions are reused
// (IAM-016). Entries are keyed by principal_version, which every change to a
// user's assignments bumps in the same transaction, so a hit is never older
// than the user's current assignments; the TTL bounds memory and staleness
// on other nodes.
const permissionCacheTTL = 5 * time.Second

// permissionCache holds each user's role assignments keyed by
// (user, principal_version).
type permissionCache struct {
	mu      sync.Mutex
	entries map[string]cachedAssignments
	loads   int // database loads, for tests
}

type cachedAssignments struct {
	version int64
	expires time.Time
	rows    []*ent.RoleAssignment
}

func (c *permissionCache) get(userID string, version int64, now time.Time) ([]*ent.RoleAssignment, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[userID]
	if !ok || entry.version != version || !now.Before(entry.expires) {
		return nil, false
	}
	return entry.rows, true
}

func (c *permissionCache) put(userID string, version int64, rows []*ent.RoleAssignment, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]cachedAssignments)
	}
	for id, entry := range c.entries {
		if !now.Before(entry.expires) {
			delete(c.entries, id)
		}
	}
	c.entries[userID] = cachedAssignments{version: version, expires: now.Add(permissionCacheTTL), rows: rows}
}

// forget drops a user's entry after a committed change to its principal.
func (c *permissionCache) forget(userID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, userID)
}

func (c *permissionCache) loaded() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loads
}

func loadAssignments(ctx context.Context, client *ent.Client, userID string) ([]*ent.RoleAssignment, error) {
	return client.RoleAssignment.Query().Where(roleassignment.UserIDEQ(userID)).Order(ent.Asc(roleassignment.FieldID)).All(ctx)
}

// cachedAssignments returns u's assignments from the cache or the catalog.
func (app *App) cachedAssignments(ctx context.Context, u *ent.User) ([]*ent.RoleAssignment, error) {
	now := app.clock().UTC()
	if rows, ok := app.permissions.get(u.ID, u.PrincipalVersion, now); ok {
		return rows, nil
	}
	rows, err := loadAssignments(ctx, app.store.Catalog, u.ID)
	if err != nil {
		return nil, err
	}
	app.permissions.mu.Lock()
	app.permissions.loads++
	app.permissions.mu.Unlock()
	app.permissions.put(u.ID, u.PrincipalVersion, rows, now)
	return rows, nil
}

func (app *App) clock() time.Time {
	if app.now != nil {
		return app.now()
	}
	return time.Now()
}

// roleRank orders built-in roles; a user's displayed role is the highest
// role among its assignments.
var roleRank = map[user.Role]int{
	user.RoleService: 1, user.RoleViewer: 2, user.RoleRequester: 3, user.RoleMember: 4,
	user.RoleManager: 5, user.RoleAdmin: 6, user.RoleOwner: 7,
}

// roleGrantsFor is the permission set of role for u: the built-in matrix, or
// the ticked permissions for the Service role (IAM-071, IAM-074).
func roleGrantsFor(u *ent.User, role user.Role) []string {
	if role == user.RoleService {
		return u.Permissions
	}
	return roleGrants[role]
}

// scopedAssignments converts assignment rows to the authoriser's form and
// returns the union of their grants (IAM-063).
func scopedAssignments(u *ent.User, rows []*ent.RoleAssignment) ([]httpapi.Assignment, []string) {
	assignments := make([]httpapi.Assignment, 0, len(rows))
	grants := []string{}
	for _, row := range rows {
		role := user.Role(row.Role)
		a := httpapi.Assignment{
			ID: row.ID, Role: string(role), Source: string(row.Source), Grants: slices.Clone(roleGrantsFor(u, role)),
			Kinds: slices.Clone(row.Kinds), Adult: row.Adult, LibraryGroups: slices.Clone(row.LibraryGroups),
		}
		if row.Ownership != nil {
			a.Ownership = string(*row.Ownership)
		}
		assignments = append(assignments, a)
		for _, grant := range a.Grants {
			if !slices.Contains(grants, grant) {
				grants = append(grants, grant)
			}
		}
	}
	return assignments, grants
}

// principalFor builds the request principal for u from its cached
// assignments (F4 steps 2–3).
func (app *App) principalFor(ctx context.Context, u *ent.User, kind httpapi.CredentialKind, credentialID string) (httpapi.Principal, error) {
	rows, err := app.cachedAssignments(ctx, u)
	if err != nil {
		return httpapi.Principal{}, err
	}
	assignments, grants := scopedAssignments(u, rows)
	return httpapi.Principal{
		UserID: u.ID, Username: u.Username, Kind: string(u.Kind), Role: string(u.Role),
		Grants: grants, Assignments: assignments, CredentialKind: kind, CredentialID: credentialID,
	}, nil
}

// assignmentSpec is a validated assignment scope.
type assignmentSpec struct {
	role      user.Role
	source    roleassignment.Source
	kinds     []string
	adult     bool
	groups    []string
	ownership *roleassignment.Ownership
	// providerID and ruleID record the provider and group rule that
	// produced an oidc_group assignment (IAM-034); the provider's default
	// role has no rule.
	providerID, ruleID string
}

// defaultAssignment is the unscoped assignment of a built-in role: every
// library group, every kind except adult, and adult for Owners (IAM-066,
// IAM-071 "Default scope").
func defaultAssignment(role user.Role) assignmentSpec {
	return assignmentSpec{role: role, source: roleassignment.SourceManual, adult: role == user.RoleOwner}
}

func (s assignmentSpec) unscoped() bool {
	return len(s.kinds) == 0 && len(s.groups) == 0 && s.ownership == nil && s.adult == (s.role == user.RoleOwner)
}

func (s assignmentSpec) matches(row *ent.RoleAssignment) bool {
	ownership := func(o *roleassignment.Ownership) string {
		if o == nil {
			return ""
		}
		return string(*o)
	}
	return string(s.role) == string(row.Role) && s.source == row.Source && s.adult == row.Adult &&
		slices.Equal(s.kinds, sortedSet(row.Kinds)) && slices.Equal(s.groups, sortedSet(row.LibraryGroups)) &&
		ownership(s.ownership) == ownership(row.Ownership)
}

func sortedSet(values []string) []string {
	out := slices.Clone(values)
	slices.Sort(out)
	return slices.Compact(out)
}

// assignmentSpecFrom validates the API input (IAM-063, IAM-065, IAM-066).
func assignmentSpecFrom(input gen.RoleAssignmentInput) (assignmentSpec, error) {
	role := user.Role(input.Role)
	if user.RoleValidator(role) != nil {
		return assignmentSpec{}, problem(422, "validation_failed", "Unknown role.")
	}
	spec := assignmentSpec{role: role, source: roleassignment.SourceManual}
	if input.Kinds != nil {
		for _, kind := range *input.Kinds {
			if !kind.Valid() {
				return assignmentSpec{}, problem(422, "validation_failed", "Unknown media kind.")
			}
			spec.kinds = append(spec.kinds, string(kind))
		}
	}
	if input.LibraryGroupIds != nil {
		for _, id := range *input.LibraryGroupIds {
			spec.groups = append(spec.groups, id.String())
		}
	}
	spec.kinds, spec.groups = sortedSet(spec.kinds), sortedSet(spec.groups)
	spec.adult = input.Adult != nil && *input.Adult
	if input.Ownership != nil {
		ownership := roleassignment.Ownership(*input.Ownership)
		if roleassignment.OwnershipValidator(ownership) != nil {
			return assignmentSpec{}, problem(422, "validation_failed", "Unknown ownership.")
		}
		spec.ownership = &ownership
	}
	if role == user.RoleOwner {
		// The Owner holds everything everywhere (IAM-071).
		if len(spec.kinds) > 0 || len(spec.groups) > 0 || spec.ownership != nil || (input.Adult != nil && !*input.Adult) {
			return assignmentSpec{}, problem(422, "validation_failed", "Owner assignments cannot be scoped.")
		}
		spec.adult = true
	}
	return spec, nil
}

// createAssignment adds an assignment for u and, when audited, records
// `role.assigned` and, for an adult opt-in, `scope.adult_granted`. The caller
// syncs the user's role and bumps its principal_version.
func createAssignment(ctx context.Context, log *auditLog, u *ent.User, spec assignmentSpec, createdBy string, audited bool) (*ent.RoleAssignment, error) {
	create := log.client.RoleAssignment.Create().SetUserID(u.ID).SetRole(roleassignment.Role(spec.role)).
		SetSource(spec.source).SetAdult(spec.adult).SetNillableOwnership(spec.ownership).SetCreatedAt(time.Now().UTC())
	if len(spec.kinds) > 0 {
		create.SetKinds(spec.kinds)
	}
	if len(spec.groups) > 0 {
		create.SetLibraryGroups(spec.groups)
	}
	if createdBy != "" {
		create.SetCreatedBy(createdBy)
	}
	if spec.providerID != "" {
		create.SetSourceProviderID(spec.providerID)
	}
	if spec.ruleID != "" {
		create.SetSourceRuleID(spec.ruleID)
	}
	row, err := create.Save(ctx)
	if err != nil || !audited {
		return row, err
	}
	record := userTarget(u)
	record.action, record.outcome = "role.assigned", auditevent.OutcomeOk
	record.diff = map[string]any{"after": assignmentDiff(row), "source": string(row.Source)}
	if err := log.record(record); err != nil {
		return nil, err
	}
	if row.Adult && spec.role != user.RoleOwner {
		adult := userTarget(u)
		adult.action, adult.outcome = "scope.adult_granted", auditevent.OutcomeOk
		adult.diff = map[string]any{"assignmentId": strconv.Itoa(row.ID), "role": string(row.Role)}
		if err := log.record(adult); err != nil {
			return nil, err
		}
	}
	return row, nil
}

func assignmentDiff(row *ent.RoleAssignment) map[string]any {
	diff := map[string]any{
		"assignmentId": strconv.Itoa(row.ID), "role": string(row.Role), "kinds": nonNil(row.Kinds),
		"adult": row.Adult, "libraryGroupIds": nonNil(row.LibraryGroups), "ownership": nil,
	}
	if row.Ownership != nil {
		diff["ownership"] = string(*row.Ownership)
	}
	return diff
}

func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// syncUserRole keeps users.role equal to the highest role among the user's
// assignments, which the Owner and Admin rules (IAM-014, IAM-073) and the
// API's `role` read. A user without assignments keeps its last role.
func syncUserRole(ctx context.Context, client *ent.Client, u *ent.User) (*ent.User, error) {
	rows, err := loadAssignments(ctx, client, u.ID)
	if err != nil || len(rows) == 0 {
		return u, err
	}
	top := user.Role(rows[0].Role)
	for _, row := range rows[1:] {
		if roleRank[user.Role(row.Role)] > roleRank[top] {
			top = user.Role(row.Role)
		}
	}
	if top == u.Role {
		return u, nil
	}
	return client.User.UpdateOne(u).SetRole(top).Save(ctx)
}

func assignmentBody(row *ent.RoleAssignment) gen.RoleAssignment {
	body := gen.RoleAssignment{
		Id: strconv.Itoa(row.ID), Role: gen.Role(row.Role), Source: gen.RoleAssignmentSource(row.Source),
		Kinds: []gen.ScopeKind{}, Adult: row.Adult, LibraryGroupIds: []openapi_types.UUID{},
		Ownership: nullable.NewNullNullable[gen.RoleAssignmentOwnership](), CreatedAt: row.CreatedAt.UTC(),
	}
	for _, kind := range row.Kinds {
		body.Kinds = append(body.Kinds, gen.ScopeKind(kind))
	}
	for _, group := range row.LibraryGroups {
		if id, err := uuid.Parse(group); err == nil {
			body.LibraryGroupIds = append(body.LibraryGroupIds, openapi_types.UUID(id))
		}
	}
	if row.Ownership != nil {
		body.Ownership = nullable.NewNullableWithValue(gen.RoleAssignmentOwnership(*row.Ownership))
	}
	return body
}

func assignmentBodies(rows []*ent.RoleAssignment) []gen.RoleAssignment {
	bodies := make([]gen.RoleAssignment, 0, len(rows))
	for _, row := range rows {
		bodies = append(bodies, assignmentBody(row))
	}
	return bodies
}

// ListRoleAssignments lists a user's assignments, oldest first.
func (app *App) ListRoleAssignments(ctx context.Context, userID string) ([]gen.RoleAssignment, error) {
	u, err := loadUser(ctx, app.store.Catalog, userID)
	if err != nil {
		return nil, err
	}
	rows, err := loadAssignments(ctx, app.store.Catalog, u.ID)
	return assignmentBodies(rows), err
}

// changedPrincipal syncs u's role, bumps its principal_version (IAM-016)
// without revoking its credentials (F2 step 5, bumpRights) and drops its
// cached permissions after the commit.
func (app *App) changedPrincipal(ctx context.Context, log *auditLog, u *ent.User) (*ent.User, error) {
	u, err := syncUserRole(ctx, log.client, u)
	if err != nil {
		return nil, err
	}
	if u, err = bumpRights(ctx, log, u); err != nil {
		return nil, err
	}
	id := u.ID
	log.afterCommit(func() { app.permissions.forget(id) })
	return u, nil
}

// checkServiceScope applies IAM-074 to an assignment of service account u:
// the actor must hold each of the account's permissions in one assignment
// whose scope contains the whole of spec, so the account never gets more
// than the actor could do itself. The actor's assignments are read in the
// transaction. Human users are not checked.
func checkServiceScope(ctx context.Context, client *ent.Client, actor, u *ent.User, spec assignmentSpec) error {
	if u.Kind != user.KindService {
		return nil
	}
	rows, err := loadAssignments(ctx, client, actor.ID)
	if err != nil {
		return err
	}
	assignments, grants := scopedAssignments(actor, rows)
	principal := httpapi.Principal{UserID: actor.ID, Grants: grants, Assignments: assignments}
	scope := httpapi.Assignment{Kinds: spec.kinds, Adult: spec.adult, LibraryGroups: spec.groups}
	if spec.ownership != nil {
		scope.Ownership = string(*spec.ownership)
	}
	for _, perm := range u.Permissions {
		if !principal.CanWithin(perm, scope) {
			return &deniedError{detail: "This assignment would give " + u.Username + " " + perm + " beyond your own scope."}
		}
	}
	return nil
}

// CreateRoleAssignment adds a manual assignment (IAM-063). Only an Owner may
// assign Owner or Admin or change an Owner (IAM-073). A service account's
// assignment must lie within the actor's own scope (IAM-074).
func (app *App) CreateRoleAssignment(ctx context.Context, userID string, input gen.RoleAssignmentInput) (gen.RoleAssignment, error) {
	spec, err := assignmentSpecFrom(input)
	if err != nil {
		return gen.RoleAssignment{}, err
	}
	var result gen.RoleAssignment
	err = app.userChange(ctx, "user:update", func(tx *store.Tx, log *auditLog, actor *ent.User) error {
		u, err := loadUser(ctx, tx.Catalog, userID)
		if err != nil {
			return err
		}
		if (u.Kind == user.KindService) != (spec.role == user.RoleService) {
			return problem(422, "validation_failed", "Service accounts hold only the Service role, and only they hold it.")
		}
		if privilegedRoles[spec.role] && actor.Role != user.RoleOwner {
			return &deniedError{detail: "Only an Owner may assign Owner or Admin."}
		}
		if err := checkActsOn(actor, u); err != nil {
			return err
		}
		if err := checkServiceScope(ctx, tx.Catalog, actor, u, spec); err != nil {
			return err
		}
		if len(spec.groups) > 0 {
			found, err := tx.Catalog.LibraryGroup.Query().Where(librarygroup.IDIn(spec.groups...)).Count(ctx)
			if err != nil {
				return err
			}
			if found != len(spec.groups) {
				return problem(422, "validation_failed", "Unknown library group.")
			}
		}
		existing, err := loadAssignments(ctx, tx.Catalog, u.ID)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(existing, spec.matches) {
			return problem(409, "conflict", "The user already holds this assignment.")
		}
		row, err := createAssignment(ctx, log, u, spec, actor.ID, true)
		if err != nil {
			return err
		}
		if _, err := app.changedPrincipal(ctx, log, u); err != nil {
			return err
		}
		result = assignmentBody(row)
		return nil
	})
	return result, err
}

// DeleteRoleAssignment removes a manual assignment, keeping one Owner
// (IAM-014) and at least one assignment per human user. A service account
// may lose its last assignment, which leaves it with no scope (IAM-071).
func (app *App) DeleteRoleAssignment(ctx context.Context, userID, assignmentID string) error {
	id, err := strconv.Atoi(assignmentID)
	if err != nil || id <= 0 {
		return problem(404, "not_found", "No such role assignment.")
	}
	return app.userChange(ctx, "user:update", func(tx *store.Tx, log *auditLog, actor *ent.User) error {
		u, err := loadUser(ctx, tx.Catalog, userID)
		if err != nil {
			return err
		}
		rows, err := loadAssignments(ctx, tx.Catalog, u.ID)
		if err != nil {
			return err
		}
		index := slices.IndexFunc(rows, func(row *ent.RoleAssignment) bool { return row.ID == id })
		if index < 0 {
			return problem(404, "not_found", "No such role assignment.")
		}
		row := rows[index]
		if row.Source != roleassignment.SourceManual {
			return problem(422, "validation_failed", "Only manual assignments can be removed here.")
		}
		if privilegedRoles[user.Role(row.Role)] && actor.Role != user.RoleOwner {
			return &deniedError{detail: "Only an Owner may remove Owner or Admin assignments."}
		}
		if err := checkActsOn(actor, u); err != nil {
			return err
		}
		if len(rows) == 1 && u.Kind == user.KindHuman {
			return problem(422, "validation_failed", "A user keeps at least one role assignment; disable the user instead.")
		}
		if row.Role == roleassignment.RoleOwner {
			if err := checkOwnerRemains(ctx, tx.Catalog, u); err != nil {
				return err
			}
		}
		if err := tx.Catalog.RoleAssignment.DeleteOne(row).Exec(ctx); err != nil {
			return err
		}
		record := userTarget(u)
		record.action, record.outcome = "role.unassigned", auditevent.OutcomeOk
		record.diff = map[string]any{"before": assignmentDiff(row), "source": string(row.Source)}
		if err := log.record(record); err != nil {
			return err
		}
		_, err = app.changedPrincipal(ctx, log, u)
		return err
	})
}
