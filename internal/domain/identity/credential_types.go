package identity

import (
	"time"

	"github.com/google/uuid"
)

type APIKey struct {
	CreatedAt time.Time
	ExpiresAt *time.Time

	Hint        string
	Id          string
	LastUsedAt  *time.Time
	Name        string
	Owner       UserSummary
	Permissions []string
	RevokedAt   *time.Time
}

type APIKeyCreated struct {
	ApiKey APIKey

	Secret string
}

type APIKeyInput struct {
	ExpiresAt    *time.Time
	Name         string
	NeverExpires *bool
	Permissions  *[]string

	Preset         *APIKeyPreset
	ServiceAccount *bool
}

type APIKeyPreset string

const (
	Automation APIKeyPreset = "automation"
	Metrics    APIKeyPreset = "metrics"
)

type IdentitySettings struct {
	BreachedPasswordOnlineCheck bool

	BundledBreachedPasswords *int
	Version                  *int
}

type IdentitySettingsInput struct {
	BreachedPasswordOnlineCheck bool
}

type LibraryGroup struct {
	CreatedAt     time.Time
	Id            uuid.UUID
	Name          string
	RootFolderIds []string
	UpdatedAt     time.Time
	Version       int
}

type LibraryGroupInput struct {
	Name          string
	RootFolderIds []string
}

type PrincipalInfo struct {
	Assignments    []RoleAssignment
	CredentialKind PrincipalCredentialKind

	LoopbackOnly bool

	Permissions []string
	Totp        struct {
		Enrolled bool

		EnrolmentRequired      bool
		RecoveryCodesRemaining int

		Required bool
	}
	User UserSummary
}

type PrincipalCredentialKind string

type Role string

type RoleAssignment struct {
	CreatedAt time.Time
	Id        string

	Kinds []ScopeKind

	LibraryGroupIds []uuid.UUID
	Ownership       *RoleAssignmentOwnership
	Role            Role
	Source          RoleAssignmentSource
}

type RoleAssignmentInput struct {
	Kinds *[]ScopeKind

	LibraryGroupIds *[]uuid.UUID

	Ownership *RoleAssignmentInputOwnership
	Role      Role
}

type RoleAssignmentInputOwnership string

type RoleAssignmentOwnership string

type RoleAssignmentSource string

type ScopeKind string

const (
	ScopeKindBook  ScopeKind = "book"
	ScopeKindComic ScopeKind = "comic"
	ScopeKindMovie ScopeKind = "movie"
	ScopeKindMusic ScopeKind = "music"
	ScopeKindTV    ScopeKind = "tv"
)

func (e ScopeKind) Valid() bool {
	switch e {
	case ScopeKindBook:
		return true
	case ScopeKindComic:
		return true
	case ScopeKindMovie:
		return true
	case ScopeKindMusic:
		return true
	case ScopeKindTV:
		return true
	default:
		return false
	}
}

type User struct {
	Assignments []RoleAssignment
	CreatedAt   time.Time
	Disabled    bool
	Id          uuid.UUID
	Kind        UserKind
	LastLoginAt *time.Time
	Role        Role
	Username    string
}

type UserInput struct {
	Password *string
	Role     Role

	Username string
}

type UserKind string

type UserSummary struct {
	Id       uuid.UUID
	Kind     UserSummaryKind
	Role     Role
	Username string
}

type UserSummaryKind string
