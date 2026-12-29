package health

import (
	"context"
	"time"
)

// Issue codes of the credential expiry check (IAM-053).
const (
	CodeCredentialExpiring = "identity.credential_expiring"
	CodeCredentialExpired  = "identity.credential_expired"
	// DefaultCredentialWarning is the warning window before expiry; the UI
	// warns at the same point (IAM-053).
	DefaultCredentialWarning = 14 * 24 * time.Hour
)

// ExpiringCredential is an unrevoked service-account API key that expires
// before the end of the warning window. It carries no secret material.
type ExpiringCredential struct {
	ID        string
	Name      string
	Owner     string
	ExpiresAt time.Time
}

// CredentialExpiryCheck raises a health issue for each service-account API
// key inside the warning window (warning) or already expired (error), so
// automation does not silently lose access (IAM-053). Keys of people are
// warned about in the UI instead.
type CredentialExpiryCheck struct {
	// List returns the unrevoked service-account keys expiring before the
	// given time.
	List   func(ctx context.Context, before time.Time) ([]ExpiringCredential, error)
	Window time.Duration
	Now    func() time.Time
}

func (CredentialExpiryCheck) ID() string   { return "credentials" }
func (CredentialExpiryCheck) Scope() Scope { return ScopeCluster }

// Disabling a service account revokes its keys and publishes
// principal.changed, which re-runs the check.
func (CredentialExpiryCheck) Triggers() []string      { return []string{"principal.changed"} }
func (CredentialExpiryCheck) Interval() time.Duration { return 15 * time.Minute }

func (c CredentialExpiryCheck) Run(ctx context.Context) ([]Issue, error) {
	if c.List == nil {
		return nil, nil
	}
	now := time.Now()
	if c.Now != nil {
		now = c.Now()
	}
	window := c.Window
	if window <= 0 {
		window = DefaultCredentialWarning
	}
	credentials, err := c.List(ctx, now.Add(window))
	if err != nil {
		return nil, err
	}
	issues := make([]Issue, 0, len(credentials))
	for _, credential := range credentials {
		code, severity := CodeCredentialExpiring, SeverityWarning
		if !now.Before(credential.ExpiresAt) {
			code, severity = CodeCredentialExpired, SeverityError
		}
		issues = append(issues, Issue{Code: code, Severity: severity, Subject: "api_key:" + credential.ID,
			Args: map[string]any{
				"credentialId": credential.ID, "kind": "api_key", "name": credential.Name,
				"owner": credential.Owner, "expiresAt": credential.ExpiresAt.UTC().Format(time.RFC3339),
			}})
	}
	return issues, nil
}
