package identity

import (
	"github.com/google/uuid"
)

type AssignableRole string

const (
	AssignableRoleAdmin     AssignableRole = "admin"
	AssignableRoleManager   AssignableRole = "manager"
	AssignableRoleMember    AssignableRole = "member"
	AssignableRoleRequester AssignableRole = "requester"
	AssignableRoleViewer    AssignableRole = "viewer"
)

func (e AssignableRole) Valid() bool {
	switch e {
	case AssignableRoleAdmin:
		return true
	case AssignableRoleManager:
		return true
	case AssignableRoleMember:
		return true
	case AssignableRoleRequester:
		return true
	case AssignableRoleViewer:
		return true
	default:
		return false
	}
}

type AssignmentScope struct {
	Kinds           *[]ScopeKind
	LibraryGroupIds *[]uuid.UUID
	Ownership       *AssignmentScopeOwnership
}

type AssignmentScopeOwnership string

const (
	AssignmentScopeOwnershipAny AssignmentScopeOwnership = "any"
	AssignmentScopeOwnershipOwn AssignmentScopeOwnership = "own"
)

func (e AssignmentScopeOwnership) Valid() bool {
	switch e {
	case AssignmentScopeOwnershipAny:
		return true
	case AssignmentScopeOwnershipOwn:
		return true
	default:
		return false
	}
}

type ForwardAuthGroupRule struct {
	ClaimValue string

	Role  ForwardAuthRole
	Scope *AssignmentScope
}

type ForwardAuthRole string

const (
	ForwardAuthRoleManager   ForwardAuthRole = "manager"
	ForwardAuthRoleMember    ForwardAuthRole = "member"
	ForwardAuthRoleRequester ForwardAuthRole = "requester"
	ForwardAuthRoleViewer    ForwardAuthRole = "viewer"
)

func (e ForwardAuthRole) Valid() bool {
	switch e {
	case ForwardAuthRoleManager:
		return true
	case ForwardAuthRoleMember:
		return true
	case ForwardAuthRoleRequester:
		return true
	case ForwardAuthRoleViewer:
		return true
	default:
		return false
	}
}

type ForwardAuthSettings struct {
	DefaultRole     *ForwardAuthRole
	DefaultScope    *AssignmentScope
	EmailHeader     string
	Enabled         bool
	GroupRules      []ForwardAuthGroupRule
	GroupsHeader    string
	Jit             bool
	MatchByUsername bool
	NameHeader      string

	TrustedProxies []string
	UserHeader     string
	Version        int
}

type ForwardAuthSettingsInput struct {
	DefaultRole  *ForwardAuthRole
	DefaultScope *AssignmentScope
	EmailHeader  *string
	Enabled      bool
	GroupRules   *[]ForwardAuthGroupRule
	GroupsHeader *string

	Jit *bool

	MatchByUsername *bool
	NameHeader      *string
	UserHeader      *string
}

type GroupRule struct {
	ClaimValue string

	Role  AssignableRole
	Scope *AssignmentScope
}

type MediaServer struct {
	CaCertificates *string

	DefaultRole       AssignableRole
	DefaultScope      AssignmentScope
	Id                uuid.UUID
	Kind              MediaServerKind
	MachineIdentifier *string
	Name              string

	SignInPolicy MediaServerSignInPolicy
	Url          string
}

type MediaServerInput struct {
	CaCertificates *string

	DefaultRole  *AssignableRole
	DefaultScope *AssignmentScope
	Kind         MediaServerKind

	MachineIdentifier *string
	Name              string

	SignInPolicy *MediaServerSignInPolicy
	Url          string
}

type MediaServerKind string

const (
	MediaServerEmby     MediaServerKind = "emby"
	MediaServerJellyfin MediaServerKind = "jellyfin"
	MediaServerPlex     MediaServerKind = "plex"
)

func (e MediaServerKind) Valid() bool {
	switch e {
	case MediaServerEmby:
		return true
	case MediaServerJellyfin:
		return true
	case MediaServerPlex:
		return true
	default:
		return false
	}
}

type MediaServerSignIn struct {
	Password  *string
	PlexToken *string
	Username  *string
}

type MediaServerSignInPolicy string

const (
	SignInAnyoneWithAccess MediaServerSignInPolicy = "anyone_with_access"
	SignInExistingUsers    MediaServerSignInPolicy = "existing_users"
	SignInOff              MediaServerSignInPolicy = "off"
)

func (e MediaServerSignInPolicy) Valid() bool {
	switch e {
	case SignInAnyoneWithAccess:
		return true
	case SignInExistingUsers:
		return true
	case SignInOff:
		return true
	default:
		return false
	}
}

type MediaServers struct {
	Items []MediaServer
}

type OIDCClaimMap struct {
	DisplayName   *string
	Email         *string
	EmailVerified *string
	Groups        *string
	Username      *string
}

type OIDCProvider struct {
	CaCertificates *string

	Claims   OIDCClaimMap
	ClientId string

	DefaultRole     *AssignableRole
	DefaultScope    *AssignmentScope
	DisplayName     string
	GroupRules      []GroupRule
	HasClientSecret bool
	HealthDetail    *string
	Healthy         bool
	Id              uuid.UUID
	Issuer          string
	Jit             bool

	RedirectUri string
	Scopes      []string
	Slug        string
}

type OIDCProviderInput struct {
	CaCertificates *string

	Claims       *OIDCClaimMap
	ClientId     string
	ClientSecret SecretChange

	DefaultRole  *AssignableRole
	DefaultScope *AssignmentScope
	DisplayName  string
	GroupRules   *[]GroupRule
	Issuer       string
	Jit          *bool
	Scopes       *[]string
	Slug         string
}

type OIDCProviders struct {
	Items []OIDCProvider
}
