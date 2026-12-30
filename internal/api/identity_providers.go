package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
)

func decodeOIDCSecret(secret nullable.Nullable[string]) identity.SecretChange {
	if !secret.IsSpecified() {
		return identity.SecretChange{}
	}
	if secret.IsNull() {
		return identity.SecretChange{Specified: true}
	}
	value, _ := secret.Get()
	return identity.SecretChange{Specified: true, Value: &value}
}

func OIDCCallbackFromWire(params gen.CompleteOidcSignInParams) identity.OIDCCallback {
	return identity.OIDCCallback{Code: params.Code, State: params.State, Error: params.Error}
}

// ParseOIDCSeed parses the BONNYREAD_OIDC_SEED JSON array and reads secret files.
func ParseOIDCSeed(value string, readFile func(string) ([]byte, error)) ([]identity.OIDCSeed, error) {
	var settings []struct {
		gen.OidcProviderInput
		ClientSecretFile string `json:"clientSecretFile,omitempty"`
	}
	if err := json.Unmarshal([]byte(value), &settings); err != nil || settings == nil {
		return nil, errors.New("BONNYREAD_OIDC_SEED must be a JSON array of providers")
	}
	seeds := make([]identity.OIDCSeed, 0, len(settings))
	for _, provider := range settings {
		if provider.ClientSecret.IsSpecified() {
			return nil, errors.New("BONNYREAD_OIDC_SEED: put client secrets in clientSecretFile")
		}
		secret := ""
		if provider.ClientSecretFile != "" {
			data, err := readFile(provider.ClientSecretFile)
			if err != nil {
				return nil, fmt.Errorf("cannot read BONNYREAD_OIDC_SEED clientSecretFile at %q", provider.ClientSecretFile)
			}
			secret = strings.TrimRight(string(data), "\r\n")
			if secret == "" {
				return nil, fmt.Errorf("BONNYREAD_OIDC_SEED clientSecretFile at %q is empty", provider.ClientSecretFile)
			}
			metrics.Secrets.Add(secret)
		}
		seeds = append(seeds, identity.NewOIDCSeed(OIDCProviderInputFromWire(provider.OidcProviderInput), secret))
	}
	return seeds, nil
}

func OIDCClaimMapFromWire(value gen.OidcClaimMap) identity.OIDCClaimMap {
	return identity.OIDCClaimMap{
		DisplayName:   value.DisplayName,
		Email:         value.Email,
		EmailVerified: value.EmailVerified,
		Groups:        value.Groups,
		Username:      value.Username,
	}
}

func AssignmentScopeFromWire(value gen.AssignmentScope) identity.AssignmentScope {
	return identity.AssignmentScope{
		Kinds: mapIdentityPtr(value.Kinds, func(item []gen.ScopeKind) []identity.ScopeKind {
			return mapIdentitySlice(item, func(item gen.ScopeKind) identity.ScopeKind { return identity.ScopeKind(item) })
		}),
		LibraryGroupIds: mapIdentityPtr(value.LibraryGroupIds, func(item []openapi_types.UUID) []uuid.UUID { return item }),
		Ownership: mapIdentityPtr(value.Ownership, func(item gen.AssignmentScopeOwnership) identity.AssignmentScopeOwnership {
			return identity.AssignmentScopeOwnership(item)
		}),
	}
}

func GroupRuleFromWire(value gen.GroupRule) identity.GroupRule {
	return identity.GroupRule{
		ClaimValue: value.ClaimValue,
		Role:       identity.AssignableRole(value.Role),
		Scope:      mapIdentityPtr(value.Scope, func(item gen.AssignmentScope) identity.AssignmentScope { return AssignmentScopeFromWire(item) }),
	}
}

func OIDCProviderInputFromWire(value gen.OidcProviderInput) identity.OIDCProviderInput {
	return identity.OIDCProviderInput{
		CaCertificates: value.CaCertificates,
		Claims:         mapIdentityPtr(value.Claims, func(item gen.OidcClaimMap) identity.OIDCClaimMap { return OIDCClaimMapFromWire(item) }),
		ClientId:       value.ClientId,
		ClientSecret:   decodeOIDCSecret(value.ClientSecret),
		DefaultRole:    mapIdentityPtr(value.DefaultRole, func(item gen.AssignableRole) identity.AssignableRole { return identity.AssignableRole(item) }),
		DefaultScope:   mapIdentityPtr(value.DefaultScope, func(item gen.AssignmentScope) identity.AssignmentScope { return AssignmentScopeFromWire(item) }),
		DisplayName:    value.DisplayName,
		GroupRules:     mapIdentityPtr(value.GroupRules, func(item []gen.GroupRule) []identity.GroupRule { return mapIdentitySlice(item, GroupRuleFromWire) }),
		Issuer:         value.Issuer,
		Jit:            value.Jit,
		Scopes:         value.Scopes,
		Slug:           value.Slug,
	}
}

func ForwardAuthGroupRuleFromWire(value gen.ForwardAuthGroupRule) identity.ForwardAuthGroupRule {
	return identity.ForwardAuthGroupRule{
		ClaimValue: value.ClaimValue,
		Role:       identity.ForwardAuthRole(value.Role),
		Scope:      mapIdentityPtr(value.Scope, func(item gen.AssignmentScope) identity.AssignmentScope { return AssignmentScopeFromWire(item) }),
	}
}

func ForwardAuthSettingsInputFromWire(value gen.ForwardAuthSettingsInput) identity.ForwardAuthSettingsInput {
	return identity.ForwardAuthSettingsInput{
		DefaultRole:  mapIdentityPtr(value.DefaultRole, func(item gen.ForwardAuthRole) identity.ForwardAuthRole { return identity.ForwardAuthRole(item) }),
		DefaultScope: mapIdentityPtr(value.DefaultScope, func(item gen.AssignmentScope) identity.AssignmentScope { return AssignmentScopeFromWire(item) }),
		EmailHeader:  value.EmailHeader,
		Enabled:      value.Enabled,
		GroupRules: mapIdentityPtr(value.GroupRules, func(item []gen.ForwardAuthGroupRule) []identity.ForwardAuthGroupRule {
			return mapIdentitySlice(item, ForwardAuthGroupRuleFromWire)
		}),
		GroupsHeader:    value.GroupsHeader,
		Jit:             value.Jit,
		MatchByUsername: value.MatchByUsername,
		NameHeader:      value.NameHeader,
		UserHeader:      value.UserHeader,
	}
}

func MediaServerInputFromWire(value gen.MediaServerInput) identity.MediaServerInput {
	return identity.MediaServerInput{
		CaCertificates:    value.CaCertificates,
		DefaultRole:       mapIdentityPtr(value.DefaultRole, func(item gen.AssignableRole) identity.AssignableRole { return identity.AssignableRole(item) }),
		DefaultScope:      mapIdentityPtr(value.DefaultScope, func(item gen.AssignmentScope) identity.AssignmentScope { return AssignmentScopeFromWire(item) }),
		Kind:              identity.MediaServerKind(value.Kind),
		MachineIdentifier: value.MachineIdentifier,
		Name:              value.Name,
		SignInPolicy: mapIdentityPtr(value.SignInPolicy, func(item gen.MediaServerSignInPolicy) identity.MediaServerSignInPolicy {
			return identity.MediaServerSignInPolicy(item)
		}),
		Url: value.Url,
	}
}

func MediaServerSignInFromWire(value gen.MediaServerSignIn) identity.MediaServerSignIn {
	return identity.MediaServerSignIn{
		Password:  value.Password,
		PlexToken: value.PlexToken,
		Username:  value.Username,
	}
}

func OIDCClaimMapToWire(value identity.OIDCClaimMap) gen.OidcClaimMap {
	return gen.OidcClaimMap{
		DisplayName:   value.DisplayName,
		Email:         value.Email,
		EmailVerified: value.EmailVerified,
		Groups:        value.Groups,
		Username:      value.Username,
	}
}

func AssignmentScopeToWire(value identity.AssignmentScope) gen.AssignmentScope {
	return gen.AssignmentScope{
		Kinds: mapIdentityPtr(value.Kinds, func(item []identity.ScopeKind) []gen.ScopeKind {
			return mapIdentitySlice(item, func(item identity.ScopeKind) gen.ScopeKind { return gen.ScopeKind(item) })
		}),
		LibraryGroupIds: mapIdentityPtr(value.LibraryGroupIds, func(item []uuid.UUID) []openapi_types.UUID { return item }),
		Ownership: mapIdentityPtr(value.Ownership, func(item identity.AssignmentScopeOwnership) gen.AssignmentScopeOwnership {
			return gen.AssignmentScopeOwnership(item)
		}),
	}
}

func GroupRuleToWire(value identity.GroupRule) gen.GroupRule {
	return gen.GroupRule{
		ClaimValue: value.ClaimValue,
		Role:       gen.AssignableRole(value.Role),
		Scope:      mapIdentityPtr(value.Scope, func(item identity.AssignmentScope) gen.AssignmentScope { return AssignmentScopeToWire(item) }),
	}
}

func OIDCProviderToWire(value identity.OIDCProvider) gen.OidcProvider {
	return gen.OidcProvider{
		CaCertificates:  value.CaCertificates,
		Claims:          OIDCClaimMapToWire(value.Claims),
		ClientId:        value.ClientId,
		DefaultRole:     mapIdentityPtr(value.DefaultRole, func(item identity.AssignableRole) gen.AssignableRole { return gen.AssignableRole(item) }),
		DefaultScope:    mapIdentityPtr(value.DefaultScope, func(item identity.AssignmentScope) gen.AssignmentScope { return AssignmentScopeToWire(item) }),
		DisplayName:     value.DisplayName,
		GroupRules:      mapIdentitySlice(value.GroupRules, GroupRuleToWire),
		HasClientSecret: value.HasClientSecret,
		HealthDetail:    value.HealthDetail,
		Healthy:         value.Healthy,
		Id:              value.Id,
		Issuer:          value.Issuer,
		Jit:             value.Jit,
		RedirectUri:     value.RedirectUri,
		Scopes:          value.Scopes,
		Slug:            value.Slug,
	}
}

func OIDCProvidersToWire(value identity.OIDCProviders) gen.OidcProviders {
	return gen.OidcProviders{
		Items: mapIdentitySlice(value.Items, OIDCProviderToWire),
	}
}

func ForwardAuthGroupRuleToWire(value identity.ForwardAuthGroupRule) gen.ForwardAuthGroupRule {
	return gen.ForwardAuthGroupRule{
		ClaimValue: value.ClaimValue,
		Role:       gen.ForwardAuthRole(value.Role),
		Scope:      mapIdentityPtr(value.Scope, func(item identity.AssignmentScope) gen.AssignmentScope { return AssignmentScopeToWire(item) }),
	}
}

func ForwardAuthSettingsToWire(value identity.ForwardAuthSettings) gen.ForwardAuthSettings {
	return gen.ForwardAuthSettings{
		DefaultRole:     mapIdentityPtr(value.DefaultRole, func(item identity.ForwardAuthRole) gen.ForwardAuthRole { return gen.ForwardAuthRole(item) }),
		DefaultScope:    mapIdentityPtr(value.DefaultScope, func(item identity.AssignmentScope) gen.AssignmentScope { return AssignmentScopeToWire(item) }),
		EmailHeader:     value.EmailHeader,
		Enabled:         value.Enabled,
		GroupRules:      mapIdentitySlice(value.GroupRules, ForwardAuthGroupRuleToWire),
		GroupsHeader:    value.GroupsHeader,
		Jit:             value.Jit,
		MatchByUsername: value.MatchByUsername,
		NameHeader:      value.NameHeader,
		TrustedProxies:  value.TrustedProxies,
		UserHeader:      value.UserHeader,
		Version:         value.Version,
	}
}

func MediaServerToWire(value identity.MediaServer) gen.MediaServer {
	return gen.MediaServer{
		CaCertificates:    value.CaCertificates,
		DefaultRole:       gen.AssignableRole(value.DefaultRole),
		DefaultScope:      AssignmentScopeToWire(value.DefaultScope),
		Id:                value.Id,
		Kind:              gen.MediaServerKind(value.Kind),
		MachineIdentifier: value.MachineIdentifier,
		Name:              value.Name,
		SignInPolicy:      gen.MediaServerSignInPolicy(value.SignInPolicy),
		Url:               value.Url,
	}
}

func MediaServersToWire(value identity.MediaServers) gen.MediaServers {
	return gen.MediaServers{
		Items: mapIdentitySlice(value.Items, MediaServerToWire),
	}
}
