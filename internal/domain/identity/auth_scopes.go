package identity

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/librarygroup"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/roleassignment"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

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

func LoadAssignments(ctx context.Context, client *ent.Client, userID string) ([]*ent.RoleAssignment, error) {
	return client.RoleAssignment.Query().Where(roleassignment.UserIDEQ(userID)).Order(ent.Asc(roleassignment.FieldID)).All(ctx)
}

// cachedAssignments returns u's assignments from the cache or the catalog.
func (app *Service) cachedAssignments(ctx context.Context, u *ent.User) ([]*ent.RoleAssignment, error) {
	now := app.now().UTC()
	if rows, ok := app.permissions.get(u.ID, u.PrincipalVersion, now); ok {
		return rows, nil
	}
	rows, err := LoadAssignments(ctx, app.store.Catalog, u.ID)
	if err != nil {
		return nil, err
	}
	app.permissions.mu.Lock()
	app.permissions.loads++
	app.permissions.mu.Unlock()
	app.permissions.put(u.ID, u.PrincipalVersion, rows, now)
	return rows, nil
}

// roleRank orders built-in roles; a user's displayed role is the highest
// role among its assignments.
var roleRank = map[user.Role]int{
	user.RoleService: 1, user.RoleViewer: 2, user.RoleRequester: 3, user.RoleMember: 4,
	user.RoleManager: 5, user.RoleAdmin: 6, user.RoleOwner: 7,
}

func (app *Service) PrincipalFor(ctx context.Context, u *ent.User, kind access.CredentialKind, credentialID string) (access.Principal, error) {
	rows, err := app.cachedAssignments(ctx, u)
	if err != nil {
		return access.Principal{}, err
	}
	assignments, grants := access.ScopedAssignments(u, rows)
	return access.Principal{
		UserID: u.ID, Username: u.Username, Kind: string(u.Kind), Role: string(u.Role),
		Grants: grants, Assignments: assignments, CredentialKind: kind, CredentialID: credentialID,
	}, nil
}

// assignmentSpec is a validated assignment scope.
type AssignmentSpec struct {
	Role user.Role

	Source roleassignment.Source

	Kinds []string

	Groups []string

	Ownership *roleassignment.Ownership
	// providerID and ruleID record the provider and group rule that
	// produced an oidc_group assignment (IAM-034); the provider's default
	// role has no rule.

	ProviderID, RuleID string
}

// defaultAssignment is the unscoped assignment of a built-in role: every
// library group and media kind (IAM-065, IAM-071).
func DefaultAssignment(role user.Role) AssignmentSpec {
	return AssignmentSpec{Role: role, Source: roleassignment.SourceManual}
}

func (s AssignmentSpec) Unscoped() bool {
	return len(s.Kinds) == 0 && len(s.Groups) == 0 && s.Ownership == nil
}

func (s AssignmentSpec) Matches(row *ent.RoleAssignment) bool {
	ownership := func(o *roleassignment.Ownership) string {
		if o == nil {
			return ""
		}
		return string(*o)
	}
	return string(s.Role) == string(row.Role) && s.Source == row.Source &&
		slices.Equal(s.Kinds, SortedSet(row.Kinds)) && slices.Equal(s.Groups, SortedSet(row.LibraryGroups)) &&
		ownership(s.Ownership) == ownership(row.Ownership)
}

func SortedSet(values []string) []string {
	out := slices.Clone(values)
	slices.Sort(out)
	return slices.Compact(out)
}

// ValidateAssignment validates the API input (IAM-063, IAM-065, IAM-066).
func ValidateAssignment(input RoleAssignmentInput) (AssignmentSpec, error) {
	role := user.Role(input.Role)
	if user.RoleValidator(role) != nil {
		return AssignmentSpec{}, problem(422, "validation_failed", "Unknown role.")
	}
	spec := AssignmentSpec{Role: role, Source: roleassignment.SourceManual}
	if input.Kinds != nil {
		for _, kind := range *input.Kinds {
			if !kind.Valid() {
				return AssignmentSpec{}, problem(422, "validation_failed", "Unknown media kind.")
			}
			spec.Kinds = append(spec.Kinds, string(kind))
		}
	}
	if input.LibraryGroupIds != nil {
		for _, id := range *input.LibraryGroupIds {
			spec.Groups = append(spec.Groups, id.String())
		}
	}
	spec.Kinds, spec.Groups = SortedSet(spec.Kinds), SortedSet(spec.Groups)
	if input.Ownership != nil {
		ownership := roleassignment.Ownership(*input.Ownership)
		if roleassignment.OwnershipValidator(ownership) != nil {
			return AssignmentSpec{}, problem(422, "validation_failed", "Unknown ownership.")
		}
		spec.Ownership = &ownership
	}
	if role == user.RoleOwner {
		// The Owner holds everything everywhere (IAM-071).
		if len(spec.Kinds) > 0 || len(spec.Groups) > 0 || spec.Ownership != nil {
			return AssignmentSpec{}, problem(422, "validation_failed", "Owner assignments cannot be scoped.")
		}
	}
	return spec, nil
}

// createAssignment adds an assignment for u and records `role.assigned`
// when audited. The caller syncs the user's role and bumps its principal_version.
func CreateAssignment(ctx context.Context, log *AuditSink, u *ent.User, spec AssignmentSpec, createdBy string, audited bool) (*ent.RoleAssignment, error) {
	create := log.Tx().Catalog.RoleAssignment.Create().SetUserID(u.ID).SetRole(roleassignment.Role(spec.Role)).
		SetSource(spec.Source).SetNillableOwnership(spec.Ownership).SetCreatedAt(time.Now().UTC())
	if len(spec.Kinds) > 0 {
		create.SetKinds(spec.Kinds)
	}
	if len(spec.Groups) > 0 {
		create.SetLibraryGroups(spec.Groups)
	}
	if createdBy != "" {
		create.SetCreatedBy(createdBy)
	}
	if spec.ProviderID != "" {
		create.SetSourceProviderID(spec.ProviderID)
	}
	if spec.RuleID != "" {
		create.SetSourceRuleID(spec.RuleID)
	}
	row, err := create.Save(ctx)
	if err != nil || !audited {
		return row, err
	}
	record := UserTarget(u)
	record.Action, record.Outcome = "role.assigned", auditevent.OutcomeOk
	record.Diff = map[string]any{"after": AssignmentDiff(row), "source": string(row.Source)}
	if err := log.Record(record); err != nil {
		return nil, err
	}
	return row, nil
}

func AssignmentDiff(row *ent.RoleAssignment) map[string]any {
	diff := map[string]any{
		"assignmentId": strconv.Itoa(row.ID), "role": string(row.Role), "kinds": NonNil(row.Kinds),
		"libraryGroupIds": NonNil(row.LibraryGroups), "ownership": nil,
	}
	if row.Ownership != nil {
		diff["ownership"] = string(*row.Ownership)
	}
	return diff
}

func NonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// syncUserRole keeps users.role equal to the highest role among the user's
// assignments, which the Owner and Admin rules (IAM-014, IAM-073) and the
// API's `role` read. A user without assignments keeps its last role.
func SyncUserRole(ctx context.Context, client *ent.Client, u *ent.User) (*ent.User, error) {
	rows, err := LoadAssignments(ctx, client, u.ID)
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

func assignmentBody(row *ent.RoleAssignment) RoleAssignment {
	body := RoleAssignment{
		Id: strconv.Itoa(row.ID), Role: Role(row.Role), Source: RoleAssignmentSource(row.Source),
		Kinds: []ScopeKind{}, LibraryGroupIds: []uuid.UUID{},
		CreatedAt: row.CreatedAt.UTC(),
	}
	for _, kind := range row.Kinds {
		body.Kinds = append(body.Kinds, ScopeKind(kind))
	}
	for _, group := range row.LibraryGroups {
		if id, err := uuid.Parse(group); err == nil {
			body.LibraryGroupIds = append(body.LibraryGroupIds, uuid.UUID(id))
		}
	}
	if row.Ownership != nil {
		body.Ownership = new(RoleAssignmentOwnership(*row.Ownership))
	}
	return body
}

func assignmentBodies(rows []*ent.RoleAssignment) []RoleAssignment {
	bodies := make([]RoleAssignment, 0, len(rows))
	for _, row := range rows {
		bodies = append(bodies, assignmentBody(row))
	}
	return bodies
}

// ListRoleAssignments lists a user's assignments, oldest first.
func (app *Service) ListRoleAssignments(ctx context.Context, userID string) ([]RoleAssignment, error) {
	u, err := LoadUser(ctx, app.store.Catalog, userID)
	if err != nil {
		return nil, err
	}
	rows, err := LoadAssignments(ctx, app.store.Catalog, u.ID)
	return assignmentBodies(rows), err
}

// changedPrincipal syncs u's role, bumps its principal_version (IAM-016)
// without revoking its credentials (F2 step 5, bumpRights) and drops its
// cached permissions after the commit.
func (app *Service) ChangedPrincipal(ctx context.Context, log *AuditSink, u *ent.User) (*ent.User, error) {
	u, err := SyncUserRole(ctx, log.Tx().Catalog, u)
	if err != nil {
		return nil, err
	}
	if u, err = BumpRights(ctx, log, u); err != nil {
		return nil, err
	}
	id := u.ID
	log.AfterCommit(func() { app.permissions.forget(id) })
	return u, nil
}

// checkServiceScope applies IAM-074 to an assignment of service account u:
// the actor must hold each of the account's permissions in one assignment
// whose scope contains the whole of spec, so the account never gets more
// than the actor could do itself. The actor's assignments are read in the
// transaction. Human users are not checked.
func checkServiceScope(ctx context.Context, client *ent.Client, actor, u *ent.User, spec AssignmentSpec) error {
	if u.Kind != user.KindService {
		return nil
	}
	rows, err := LoadAssignments(ctx, client, actor.ID)
	if err != nil {
		return err
	}
	assignments, grants := access.ScopedAssignments(actor, rows)
	principal := access.Principal{UserID: actor.ID, Grants: grants, Assignments: assignments}
	scope := access.Assignment{Kinds: spec.Kinds, LibraryGroups: spec.Groups}
	if spec.Ownership != nil {
		scope.Ownership = string(*spec.Ownership)
	}
	for _, perm := range u.Permissions {
		if !principal.CanWithin(perm, scope) {
			return &DeniedError{Detail: "This assignment would give " + u.Username + " " + perm + " beyond your own scope."}
		}
	}
	return nil
}

// CreateRoleAssignment adds a manual assignment (IAM-063). Only an Owner may
// assign Owner or Admin or change an Owner (IAM-073). A service account's
// assignment must lie within the actor's own scope (IAM-074).
func (app *Service) CreateRoleAssignment(ctx context.Context, userID string, input RoleAssignmentInput) (RoleAssignment, error) {
	spec, err := ValidateAssignment(input)
	if err != nil {
		return RoleAssignment{}, err
	}
	var result RoleAssignment
	err = app.UserChange(ctx, "user:update", func(tx *store.Tx, log *AuditSink, actor *ent.User) error {
		u, err := LoadUser(ctx, tx.Catalog, userID)
		if err != nil {
			return err
		}
		if (u.Kind == user.KindService) != (spec.Role == user.RoleService) {
			return problem(422, "validation_failed", "Service accounts hold only the Service role, and only they hold it.")
		}
		if privilegedRoles[spec.Role] && actor.Role != user.RoleOwner {
			return &DeniedError{Detail: "Only an Owner may assign Owner or Admin."}
		}
		if err := CheckActsOn(actor, u); err != nil {
			return err
		}
		if err := checkServiceScope(ctx, tx.Catalog, actor, u, spec); err != nil {
			return err
		}
		if len(spec.Groups) > 0 {
			found, err := tx.Catalog.LibraryGroup.Query().Where(librarygroup.IDIn(spec.Groups...)).Count(ctx)
			if err != nil {
				return err
			}
			if found != len(spec.Groups) {
				return problem(422, "validation_failed", "Unknown library group.")
			}
		}
		existing, err := LoadAssignments(ctx, tx.Catalog, u.ID)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(existing, spec.Matches) {
			return problem(409, "conflict", "The user already holds this assignment.")
		}
		row, err := CreateAssignment(ctx, log, u, spec, actor.ID, true)
		if err != nil {
			return err
		}
		if _, err := app.ChangedPrincipal(ctx, log, u); err != nil {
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
func (app *Service) DeleteRoleAssignment(ctx context.Context, userID, assignmentID string) error {
	id, err := strconv.Atoi(assignmentID)
	if err != nil || id <= 0 {
		return problem(404, "not_found", "No such role assignment.")
	}
	return app.UserChange(ctx, "user:update", func(tx *store.Tx, log *AuditSink, actor *ent.User) error {
		u, err := LoadUser(ctx, tx.Catalog, userID)
		if err != nil {
			return err
		}
		rows, err := LoadAssignments(ctx, tx.Catalog, u.ID)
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
			return &DeniedError{Detail: "Only an Owner may remove Owner or Admin assignments."}
		}
		if err := CheckActsOn(actor, u); err != nil {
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
		record := UserTarget(u)
		record.Action, record.Outcome = "role.unassigned", auditevent.OutcomeOk
		record.Diff = map[string]any{"before": AssignmentDiff(row), "source": string(row.Source)}
		if err := log.Record(record); err != nil {
			return err
		}
		_, err = app.ChangedPrincipal(ctx, log, u)
		return err
	})
}

// PermissionLoads returns the number of assignment loads from the catalog.
func (app *Service) PermissionLoads() int { return app.permissions.loaded() }
