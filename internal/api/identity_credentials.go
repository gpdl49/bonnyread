package api

import (
	"errors"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
)

func identityNullable[T any](value *T) nullable.Nullable[T] {
	if value == nil {
		return nullable.NewNullNullable[T]()
	}
	return nullable.NewNullableWithValue(*value)
}

func mapIdentityPtr[A, B any](value *A, convert func(A) B) *B {
	if value == nil {
		return nil
	}
	result := convert(*value)
	return &result
}

// IdentityResults maps a result list, retaining the original nil and empty distinctions.
func IdentityResults[A, B any](values []A, convert func(A) B) []B {
	return mapIdentitySlice(values, convert)
}

func mapIdentitySlice[A, B any](values []A, convert func(A) B) []B {
	if values == nil {
		return nil
	}
	result := make([]B, len(values))
	for i, value := range values {
		result[i] = convert(value)
	}
	return result
}

func APIKeyInputFromWire(value gen.ApiKeyInput) identity.APIKeyInput {
	return identity.APIKeyInput{
		ExpiresAt:      value.ExpiresAt,
		Name:           value.Name,
		NeverExpires:   value.NeverExpires,
		Permissions:    value.Permissions,
		Preset:         mapIdentityPtr(value.Preset, func(item gen.ApiKeyPreset) identity.APIKeyPreset { return identity.APIKeyPreset(item) }),
		ServiceAccount: value.ServiceAccount,
	}
}

func RoleAssignmentInputFromWire(value gen.RoleAssignmentInput) identity.RoleAssignmentInput {
	return identity.RoleAssignmentInput{
		Kinds: mapIdentityPtr(value.Kinds, func(item []gen.ScopeKind) []identity.ScopeKind {
			return mapIdentitySlice(item, func(item gen.ScopeKind) identity.ScopeKind { return identity.ScopeKind(item) })
		}),
		LibraryGroupIds: mapIdentityPtr(value.LibraryGroupIds, func(item []openapi_types.UUID) []uuid.UUID { return item }),
		Ownership: mapIdentityPtr(value.Ownership, func(item gen.RoleAssignmentInputOwnership) identity.RoleAssignmentInputOwnership {
			return identity.RoleAssignmentInputOwnership(item)
		}),
		Role: identity.Role(value.Role),
	}
}

func UserInputFromWire(value gen.UserInput) identity.UserInput {
	return identity.UserInput{
		Password: value.Password,
		Role:     identity.Role(value.Role),
		Username: value.Username,
	}
}

func LibraryGroupInputFromWire(value gen.LibraryGroupInput) identity.LibraryGroupInput {
	return identity.LibraryGroupInput{
		Name:          value.Name,
		RootFolderIds: value.RootFolderIds,
	}
}

func IdentitySettingsInputFromWire(value gen.IdentitySettingsInput) identity.IdentitySettingsInput {
	return identity.IdentitySettingsInput{
		BreachedPasswordOnlineCheck: value.BreachedPasswordOnlineCheck,
	}
}

func UserSummaryToWire(value identity.UserSummary) gen.UserSummary {
	return gen.UserSummary{
		Id:       value.Id,
		Kind:     gen.UserSummaryKind(value.Kind),
		Role:     gen.Role(value.Role),
		Username: value.Username,
	}
}

func APIKeyToWire(value identity.APIKey) gen.ApiKey {
	if value.Id == "" {
		return gen.ApiKey{}
	}
	return gen.ApiKey{
		CreatedAt:   value.CreatedAt,
		ExpiresAt:   identityNullable(value.ExpiresAt),
		Hint:        value.Hint,
		Id:          value.Id,
		LastUsedAt:  identityNullable(value.LastUsedAt),
		Name:        value.Name,
		Owner:       UserSummaryToWire(value.Owner),
		Permissions: value.Permissions,
		RevokedAt:   identityNullable(value.RevokedAt),
	}
}

func APIKeyCreatedToWire(value identity.APIKeyCreated) gen.ApiKeyCreated {
	return gen.ApiKeyCreated{
		ApiKey: APIKeyToWire(value.ApiKey),
		Secret: value.Secret,
	}
}

func RoleAssignmentToWire(value identity.RoleAssignment) gen.RoleAssignment {
	if value.Id == "" {
		return gen.RoleAssignment{}
	}
	return gen.RoleAssignment{
		CreatedAt:       value.CreatedAt,
		Id:              value.Id,
		Kinds:           mapIdentitySlice(value.Kinds, func(item identity.ScopeKind) gen.ScopeKind { return gen.ScopeKind(item) }),
		LibraryGroupIds: value.LibraryGroupIds,
		Ownership: identityNullable(mapIdentityPtr(value.Ownership, func(item identity.RoleAssignmentOwnership) gen.RoleAssignmentOwnership {
			return gen.RoleAssignmentOwnership(item)
		})),
		Role:   gen.Role(value.Role),
		Source: gen.RoleAssignmentSource(value.Source),
	}
}

func UserToWire(value identity.User) gen.User {
	if value.Username == "" {
		return gen.User{}
	}
	return gen.User{
		Assignments: mapIdentitySlice(value.Assignments, RoleAssignmentToWire),
		CreatedAt:   value.CreatedAt,
		Disabled:    value.Disabled,
		Id:          value.Id,
		Kind:        gen.UserKind(value.Kind),
		LastLoginAt: identityNullable(value.LastLoginAt),
		Role:        gen.Role(value.Role),
		Username:    value.Username,
	}
}

func LibraryGroupToWire(value identity.LibraryGroup) gen.LibraryGroup {
	return gen.LibraryGroup{
		CreatedAt:     value.CreatedAt,
		Id:            value.Id,
		Name:          value.Name,
		RootFolderIds: value.RootFolderIds,
		UpdatedAt:     value.UpdatedAt,
		Version:       value.Version,
	}
}

func IdentitySettingsToWire(value identity.IdentitySettings) gen.IdentitySettings {
	return gen.IdentitySettings{
		BreachedPasswordOnlineCheck: value.BreachedPasswordOnlineCheck,
		BundledBreachedPasswords:    value.BundledBreachedPasswords,
		Version:                     value.Version,
	}
}

func PrincipalInfoToWire(value identity.PrincipalInfo) gen.Principal {
	result := gen.Principal{
		Assignments:    mapIdentitySlice(value.Assignments, RoleAssignmentToWire),
		CredentialKind: gen.PrincipalCredentialKind(value.CredentialKind),
		LoopbackOnly:   value.LoopbackOnly,
		Permissions:    value.Permissions,
		User:           UserSummaryToWire(value.User),
	}
	result.Totp.Enrolled = value.Totp.Enrolled
	result.Totp.EnrolmentRequired = value.Totp.EnrolmentRequired
	result.Totp.RecoveryCodesRemaining = value.Totp.RecoveryCodesRemaining
	result.Totp.Required = value.Totp.Required
	return result
}

// translatedIdentityError preserves underlying failures when an operation
// returns a refusal joined with another error, such as a listener rollback.
type translatedIdentityError struct {
	error
	response error
}

func (e *translatedIdentityError) Unwrap() []error { return []error{e.response, e.error} }

// IdentityProblem maps domain refusals and retry delays at the HTTP boundary.
func IdentityProblem(err error) error {
	if _, translated := err.(*translatedIdentityError); translated {
		return err
	}
	if refusal, ok := errors.AsType[*identity.Problem](err); ok {
		response := &Problem{Status: refusal.Status, Code: refusal.Code, Detail: refusal.Detail}
		if err == refusal {
			return response
		}
		return &translatedIdentityError{error: err, response: response}
	}
	if throttle, ok := errors.AsType[*identity.ThrottleError](err); ok {
		response := Throttled(throttle.Retry)
		if err == throttle {
			return response
		}
		return &translatedIdentityError{error: err, response: response}
	}
	return err
}

func IdentityPrincipalResult(principal access.Principal, err error) (access.Principal, error) {
	return principal, IdentityProblem(err)
}
