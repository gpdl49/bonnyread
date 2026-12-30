// Package credentials resolves metadata-source credentials (MET-085) and
// stores the secrets an Admin supplies, plus the TVDB bearer token
// (MET-016), in the catalog's credential table.
//
// Resolution per source is: the user credential, then the project key
// compiled into internal/platform/projectkeys, then none. Secrets never appear in
// errors, logs or formatted values from this package; every value it hands
// out is also added to the process redaction set (metrics.Secrets).
package credentials

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/projectkeys"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/credential"
)

// Origin says where a resolved credential came from.
type Origin string

const (
	OriginNone    Origin = ""
	OriginProject Origin = "project"
	OriginUser    Origin = "user"
)

// Kind is a credential row kind.
type Kind string

const (
	KindAPIKey Kind = "api_key"
	KindPIN    Kind = "pin"
	KindToken  Kind = "token"
)

// MaxSecretLength bounds a stored API key or PIN.
const MaxSecretLength = 1024

var (
	// ErrUnknownSource rejects a source without a credential slot.
	ErrUnknownSource = errors.New("credentials: unknown source")
	// ErrUnsupportedKind rejects a kind the source does not accept from an
	// operator (for example a PIN for TMDb).
	ErrUnsupportedKind = errors.New("credentials: kind not supported for source")
	// ErrNoCredential means neither a user credential nor a project key is
	// available, so the source is disabled (MET-085).
	ErrNoCredential = errors.New("credentials: no credential for source")
	// ErrInvalidSecret rejects an empty, oversized or multi-line secret.
	ErrInvalidSecret = errors.New("credentials: invalid secret")
)

// Supported reports whether source has credential slots, and whether an
// operator may set the given kind for it. Only TVDB takes a subscriber PIN.
func Supported(source projectkeys.Source, kind Kind) bool {
	if !projectkeys.Known(source) {
		return false
	}
	switch kind {
	case KindAPIKey:
		return true
	case KindPIN:
		return source == projectkeys.TVDB
	default:
		return false
	}
}

// Resolver reads credentials from the catalog and the build's project keys.
type Resolver struct {
	catalog *ent.Client
	// project returns the build's key; tests replace it.
	project func(projectkeys.Source) (string, bool)
}

// NewResolver returns a resolver over catalog.
func NewResolver(catalog *ent.Client) *Resolver {
	return NewResolverWithProjectKeys(catalog, projectkeys.Key)
}

// NewResolverWithProjectKeys takes the project key lookup for this resolver.
func NewResolverWithProjectKeys(catalog *ent.Client, project func(projectkeys.Source) (string, bool)) *Resolver {
	return &Resolver{catalog: catalog, project: project}
}

// APIKey is a resolved API key and where it came from.
type APIKey struct {
	Key    string
	Origin Origin
}

func (k APIKey) String() string             { return fmt.Sprintf("api key (origin %q)", k.Origin) }
func (k APIKey) GoString() string           { return k.String() }
func (k APIKey) LogValue() slog.Value       { return slog.StringValue(k.String()) }
func (k APIKey) Format(f fmt.State, _ rune) { fmt.Fprint(f, k.String()) }

// TVDB is the input to TVDB's /login: the API key, the optional subscriber
// PIN, and the key's origin (MET-016).
type TVDB struct {
	APIKey string
	PIN    string
	Origin Origin
}

func (c TVDB) String() string {
	return fmt.Sprintf("tvdb credentials (origin %q, pin %t)", c.Origin, c.PIN != "")
}
func (c TVDB) GoString() string           { return c.String() }
func (c TVDB) LogValue() slog.Value       { return slog.StringValue(c.String()) }
func (c TVDB) Format(f fmt.State, _ rune) { fmt.Fprint(f, c.String()) }

// APIKey resolves source's API key: user credential, project key, none.
// With none it returns ErrNoCredential.
func (r *Resolver) APIKey(ctx context.Context, source projectkeys.Source) (APIKey, error) {
	if !projectkeys.Known(source) {
		return APIKey{}, ErrUnknownSource
	}
	user, err := r.secret(ctx, source, OriginUser, KindAPIKey)
	if err != nil {
		return APIKey{}, err
	}
	if user != "" {
		metrics.Secrets.Add(user)
		return APIKey{Key: user, Origin: OriginUser}, nil
	}
	if key, ok := r.project(source); ok {
		metrics.Secrets.Add(key)
		return APIKey{Key: key, Origin: OriginProject}, nil
	}
	return APIKey{}, ErrNoCredential
}

// TVDB resolves the TVDB API key and the optional subscriber PIN. The PIN
// applies to whichever key is in use.
func (r *Resolver) TVDB(ctx context.Context) (TVDB, error) {
	key, err := r.APIKey(ctx, projectkeys.TVDB)
	if err != nil {
		return TVDB{}, err
	}
	pin, err := r.secret(ctx, projectkeys.TVDB, OriginUser, KindPIN)
	if err != nil {
		return TVDB{}, err
	}
	metrics.Secrets.Add(pin)
	return TVDB{APIKey: key.Key, PIN: pin, Origin: key.Origin}, nil
}

// Status describes a source's credentials without their values.
type Status struct {
	Source     projectkeys.Source
	ProjectKey bool   // the build carries a project key
	UserKey    bool   // an Admin set an override
	PIN        bool   // an Admin set a subscriber PIN (TVDB only)
	Origin     Origin // the key resolution would use now
	// Validation and LastValidatedAt describe the most recent test of the
	// key in use (MET-091); unknown when it was never tested or changed.
	Validation      Validation
	LastValidatedAt *time.Time
}

// Status reports source's credential presence.
func (r *Resolver) Status(ctx context.Context, source projectkeys.Source) (Status, error) {
	if !projectkeys.Known(source) {
		return Status{}, ErrUnknownSource
	}
	rows, err := r.catalog.Credential.Query().
		Where(credential.SourceEQ(string(source)), credential.OriginEQ(credential.OriginUser), credential.SecretNEQ("")).
		Select(credential.FieldKind).Strings(ctx)
	if err != nil {
		return Status{}, err
	}
	_, project := r.project(source)
	status := Status{Source: source, ProjectKey: project}
	for _, kind := range rows {
		switch Kind(kind) {
		case KindAPIKey:
			status.UserKey = true
		case KindPIN:
			status.PIN = source == projectkeys.TVDB
		}
	}
	switch {
	case status.UserKey:
		status.Origin = OriginUser
	case status.ProjectKey:
		status.Origin = OriginProject
	}
	status.Validation, status.LastValidatedAt, err = ValidationOf(ctx, r.catalog, source, status.Origin)
	if err != nil {
		return Status{}, err
	}
	return status, nil
}

func (r *Resolver) secret(ctx context.Context, source projectkeys.Source, origin Origin, kind Kind) (string, error) {
	return readSecret(ctx, r.catalog, source, origin, kind)
}

func readSecret(ctx context.Context, client *ent.Client, source projectkeys.Source, origin Origin, kind Kind) (string, error) {
	row, err := client.Credential.Query().
		Where(credential.SourceEQ(string(source)), credential.OriginEQ(credential.Origin(origin)), credential.KindEQ(credential.Kind(kind))).
		Only(ctx)
	if ent.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read %s %s credential: %w", source, kind, err)
	}
	return row.Secret, nil
}

// ValidSecret reports whether secret can be stored: printable ASCII, from
// 1 to MaxSecretLength bytes.
func ValidSecret(secret string) bool {
	if secret == "" || len(secret) > MaxSecretLength {
		return false
	}
	for i := range len(secret) {
		if secret[i] < 0x20 || secret[i] > 0x7e {
			return false
		}
	}
	return true
}

// SetUser stores the operator's API key or PIN for source. client may be a
// transaction's client so the change commits with its audit event. Cached
// tokens for the source are removed, and every stored test verdict reset,
// because they belong to the previous credentials.
func SetUser(ctx context.Context, client *ent.Client, source projectkeys.Source, kind Kind, secret string) error {
	if !Supported(source, kind) {
		if !projectkeys.Known(source) {
			return ErrUnknownSource
		}
		return ErrUnsupportedKind
	}
	if !ValidSecret(secret) {
		return ErrInvalidSecret
	}
	if err := upsert(ctx, client, source, OriginUser, kind, secret, nil); err != nil {
		return err
	}
	metrics.Secrets.Add(secret)
	return dropTokens(ctx, client, source)
}

// DeleteUser removes the operator's API key or PIN for source and reports
// whether one was set. Cached tokens for the source are removed with it.
func DeleteUser(ctx context.Context, client *ent.Client, source projectkeys.Source, kind Kind) (bool, error) {
	if !Supported(source, kind) {
		if !projectkeys.Known(source) {
			return false, ErrUnknownSource
		}
		return false, ErrUnsupportedKind
	}
	count, err := client.Credential.Delete().Where(credential.SourceEQ(string(source)),
		credential.OriginEQ(credential.OriginUser), credential.KindEQ(credential.Kind(kind))).Exec(ctx)
	if err != nil {
		return false, fmt.Errorf("delete %s %s credential: %w", source, kind, err)
	}
	if count == 0 {
		return false, nil
	}
	return true, dropTokens(ctx, client, source)
}

// dropTokens removes source's cached tokens and resets its test verdicts:
// a PIN change alters what /login receives for every key origin.
func dropTokens(ctx context.Context, client *ent.Client, source projectkeys.Source) error {
	_, err := client.Credential.Delete().
		Where(credential.SourceEQ(string(source)), credential.KindEQ(credential.KindToken)).Exec(ctx)
	if err != nil {
		return fmt.Errorf("drop %s tokens: %w", source, err)
	}
	_, err = client.Credential.Update().
		Where(credential.SourceEQ(string(source)), credential.KindEQ(credential.KindAPIKey)).
		SetStatus(credential.StatusUnknown).ClearLastValidatedAt().Save(ctx)
	if err != nil {
		return fmt.Errorf("reset %s validation: %w", source, err)
	}
	return nil
}

// upsert writes one row atomically on both dialects; replicas may race on
// the first save. The statement carries the secret only as a parameter, and
// errors never include it.
func upsert(ctx context.Context, client *ent.Client, source projectkeys.Source, origin Origin, kind Kind, secret string, expiresAt *time.Time) error {
	var expires any
	if expiresAt != nil {
		expires = expiresAt.UTC()
	}
	// Both supported databases accept numbered parameters.
	_, err := client.ExecContext(ctx, `INSERT INTO credentials (source, origin, kind, secret, expires_at, status, last_validated_at)
		VALUES ($1, $2, $3, $4, $5, 'unknown', NULL)
		ON CONFLICT (source, origin, kind) DO UPDATE SET secret = excluded.secret,
			expires_at = excluded.expires_at, status = 'unknown', last_validated_at = NULL`,
		string(source), string(origin), string(kind), secret, expires)
	if err != nil {
		// Driver errors can quote statement parameters; keep only the
		// context error, if any.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("save %s %s credential: %w", source, kind, ctxErr)
		}
		return fmt.Errorf("save %s %s credential: database error", source, kind)
	}
	return nil
}
