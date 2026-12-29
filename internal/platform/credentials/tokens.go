package credentials

import (
	"context"
	"fmt"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/projectkeys"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/credential"
)

// TokenStore caches a source's bearer token in the catalog, so every
// replica and restart reuses it (MET-016). It matches the TVDB client's
// token store interface.
type TokenStore interface {
	Token(ctx context.Context) (token string, expiresAt time.Time, ok bool, err error)
	SaveToken(ctx context.Context, token string, expiresAt time.Time) error
}

// tokenStore keeps one token row per key origin: a token obtained with the
// project key is not reused after an Admin sets an override, or the reverse.
// Changing the user key or PIN removes the source's tokens (SetUser,
// DeleteUser).
type tokenStore struct {
	resolver *Resolver
	source   projectkeys.Source
}

var _ TokenStore = (*tokenStore)(nil)

// TVDBTokens returns the catalog-backed TVDB bearer token store.
func (r *Resolver) TVDBTokens() TokenStore {
	return &tokenStore{resolver: r, source: projectkeys.TVDB}
}

// Token returns the cached token for the key origin in use. ok is false when
// none is cached or no credential is available. The stored expiry is
// returned as is (zero when unknown); the client decides when to renew.
func (s *tokenStore) Token(ctx context.Context) (string, time.Time, bool, error) {
	origin, err := s.origin(ctx)
	if err != nil || origin == OriginNone {
		return "", time.Time{}, false, err
	}
	row, err := s.resolver.catalog.Credential.Query().Where(credential.SourceEQ(string(s.source)),
		credential.OriginEQ(credential.Origin(origin)), credential.KindEQ(credential.KindToken)).Only(ctx)
	if ent.IsNotFound(err) {
		return "", time.Time{}, false, nil
	}
	if err != nil {
		return "", time.Time{}, false, fmt.Errorf("read %s token: %w", s.source, err)
	}
	if row.Secret == "" {
		return "", time.Time{}, false, nil
	}
	metrics.Secrets.Add(row.Secret)
	var expiresAt time.Time
	if row.ExpiresAt != nil {
		expiresAt = row.ExpiresAt.UTC()
	}
	return row.Secret, expiresAt, true, nil
}

// SaveToken replaces the cached token for the key origin in use. It returns
// ErrNoCredential when no key is available, because such a token cannot
// have been issued for the current credentials.
func (s *tokenStore) SaveToken(ctx context.Context, token string, expiresAt time.Time) error {
	if !ValidSecret(token) {
		return ErrInvalidSecret
	}
	origin, err := s.origin(ctx)
	if err != nil {
		return err
	}
	if origin == OriginNone {
		return ErrNoCredential
	}
	var expires *time.Time
	if !expiresAt.IsZero() {
		expires = &expiresAt
	}
	metrics.Secrets.Add(token)
	return upsert(ctx, s.resolver.catalog, s.source, origin, KindToken, token, expires)
}

func (s *tokenStore) origin(ctx context.Context) (Origin, error) {
	status, err := s.resolver.Status(ctx, s.source)
	return status.Origin, err
}
