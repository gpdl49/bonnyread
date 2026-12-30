package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
)

var _ httpapi.ScopeBackend = (*App)(nil)

func matchIdentityVersion(tag string) func(int) bool {
	return func(version int) bool { return tag == httpapi.NamingETag(version) }
}

func (app *App) Login(ctx context.Context, name, password string) (identity.LoginSession, error) {
	value, err := app.credentials.Login(ctx, name, password)
	return value, httpapi.IdentityProblem(err)
}

func (app *App) LoginTOTP(ctx context.Context, challenge, code, recoveryCode string) (identity.LoginSession, error) {
	value, err := app.credentials.LoginTOTP(ctx, challenge, code, recoveryCode)
	return value, httpapi.IdentityProblem(err)
}

func (app *App) Logout(ctx context.Context, token string) error {
	return httpapi.IdentityProblem(app.credentials.Logout(ctx, token))
}

func (app *App) ThrottleCodeCheck(ctx context.Context) error {
	return httpapi.IdentityProblem(app.credentials.ThrottleCodeCheck(ctx))
}

func (app *App) CodeCheckFailed(ctx context.Context) error {
	return httpapi.IdentityProblem(app.credentials.CodeCheckFailed(ctx))
}

func (app *App) GetPrincipal(ctx context.Context) (gen.Principal, error) {
	value, err := app.credentials.GetPrincipal(ctx)
	return httpapi.PrincipalInfoToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) CreateAPIKey(ctx context.Context, input gen.ApiKeyInput) (gen.ApiKeyCreated, error) {
	value, err := app.credentials.CreateAPIKey(ctx, httpapi.APIKeyInputFromWire(input))
	return httpapi.APIKeyCreatedToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) ListAPIKeys(ctx context.Context) ([]gen.ApiKey, error) {
	value, err := app.credentials.ListAPIKeys(ctx)
	return httpapi.IdentityResults(value, httpapi.APIKeyToWire), httpapi.IdentityProblem(err)
}

func (app *App) RevokeAPIKey(ctx context.Context, id string) error {
	return httpapi.IdentityProblem(app.credentials.RevokeAPIKey(ctx, id))
}

func (app *App) ListUsers(ctx context.Context) ([]gen.User, error) {
	value, err := app.credentials.ListUsers(ctx)
	return httpapi.IdentityResults(value, httpapi.UserToWire), httpapi.IdentityProblem(err)
}

func (app *App) CreateUser(ctx context.Context, input gen.UserInput) (gen.User, error) {
	value, err := app.credentials.CreateUser(ctx, httpapi.UserInputFromWire(input))
	return httpapi.UserToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) DisableUser(ctx context.Context, id string) (gen.User, error) {
	value, err := app.credentials.DisableUser(ctx, id)
	return httpapi.UserToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) EnableUser(ctx context.Context, id string) (gen.User, error) {
	value, err := app.credentials.EnableUser(ctx, id)
	return httpapi.UserToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) SetUserRole(ctx context.Context, id string, role gen.Role) (gen.UserSummary, error) {
	value, err := app.credentials.SetUserRole(ctx, id, identity.Role(role))
	return httpapi.UserSummaryToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) SetUserPassword(ctx context.Context, id, password string) error {
	return httpapi.IdentityProblem(app.credentials.SetUserPassword(ctx, id, password))
}

func (app *App) ChangePassword(ctx context.Context, current, replacement string) error {
	return httpapi.IdentityProblem(app.credentials.ChangePassword(ctx, current, replacement))
}

func (app *App) ListRoleAssignments(ctx context.Context, id string) ([]gen.RoleAssignment, error) {
	value, err := app.credentials.ListRoleAssignments(ctx, id)
	return httpapi.IdentityResults(value, httpapi.RoleAssignmentToWire), httpapi.IdentityProblem(err)
}

func (app *App) CreateRoleAssignment(ctx context.Context, id string, input gen.RoleAssignmentInput) (gen.RoleAssignment, error) {
	value, err := app.credentials.CreateRoleAssignment(ctx, id, httpapi.RoleAssignmentInputFromWire(input))
	return httpapi.RoleAssignmentToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) DeleteRoleAssignment(ctx context.Context, id, assignmentID string) error {
	return httpapi.IdentityProblem(app.credentials.DeleteRoleAssignment(ctx, id, assignmentID))
}

func (app *App) ListLibraryGroups(ctx context.Context) ([]gen.LibraryGroup, error) {
	value, err := app.credentials.ListLibraryGroups(ctx)
	return httpapi.IdentityResults(value, httpapi.LibraryGroupToWire), httpapi.IdentityProblem(err)
}

func (app *App) GetLibraryGroup(ctx context.Context, id string) (gen.LibraryGroup, error) {
	value, err := app.credentials.GetLibraryGroup(ctx, id)
	return httpapi.LibraryGroupToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) CreateLibraryGroup(ctx context.Context, input gen.LibraryGroupInput) (gen.LibraryGroup, error) {
	value, err := app.credentials.CreateLibraryGroup(ctx, httpapi.LibraryGroupInputFromWire(input))
	return httpapi.LibraryGroupToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) ReplaceLibraryGroup(ctx context.Context, id, tag string, input gen.LibraryGroupInput) (gen.LibraryGroup, error) {
	value, err := app.credentials.ReplaceLibraryGroup(ctx, id, matchIdentityVersion(tag), httpapi.LibraryGroupInputFromWire(input))
	return httpapi.LibraryGroupToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) DeleteLibraryGroup(ctx context.Context, id, tag string) error {
	return httpapi.IdentityProblem(app.credentials.DeleteLibraryGroup(ctx, id, matchIdentityVersion(tag)))
}

func (app *App) GetIdentitySettings(ctx context.Context) (gen.IdentitySettings, error) {
	value, err := app.credentials.GetIdentitySettings(ctx)
	return httpapi.IdentitySettingsToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) ReplaceIdentitySettings(ctx context.Context, input gen.IdentitySettingsInput) (gen.IdentitySettings, error) {
	value, err := app.credentials.ReplaceIdentitySettings(ctx, httpapi.IdentitySettingsInputFromWire(input))
	return httpapi.IdentitySettingsToWire(value), httpapi.IdentityProblem(err)
}

// Authenticate resolves a session cookie or an API key to its principal
// (F4 steps 1–3). The credential must carry the user's current
// principal_version (IAM-016).
func (app *App) Authenticate(ctx context.Context, kind access.CredentialKind, secret string) (access.Principal, error) {
	switch kind {
	case access.CredentialSession:
		return httpapi.IdentityPrincipalResult(app.credentials.AuthenticateSession(ctx, secret))
	case access.CredentialDevice:
		return httpapi.IdentityPrincipalResult(app.localSignIn.AuthenticateDevice(ctx, secret))
	case access.CredentialAPIKey:
		return httpapi.IdentityPrincipalResult(app.credentials.AuthenticateAPIKey(ctx, secret))
	}
	return access.Principal{}, nil
}
