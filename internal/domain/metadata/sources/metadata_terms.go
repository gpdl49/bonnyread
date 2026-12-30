package sources

import (
	"context"
	"time"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/platform/credentials"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/projectkeys"
)

// TMDb 180-day rule health (MET-066, MET-098).
const (
	TermsCheckID        = "metadata_terms"
	CodeTMDbTermsPurged = "metadata.tmdb_terms_purged"
)

// metadataTermsCheck reports cached TMDb documents that the daily terms sweep
// purged and no refresh has restored yet, with the count and the likely cause.
// A full refresh of every purged document resolves it.
type TermsCheck struct {
	Repository *metadatarepo.Repository
	Resolver   func() *credentials.Resolver
}

func (TermsCheck) ID() string              { return TermsCheckID }
func (TermsCheck) Scope() health.Scope     { return health.ScopeCluster }
func (TermsCheck) Interval() time.Duration { return time.Hour }
func (TermsCheck) Triggers() []string      { return nil }

func (check TermsCheck) Run(ctx context.Context) ([]health.Issue, error) {
	count, err := check.Repository.CountPurgedMetadataDocs(ctx, string(tmdb.SourceID))
	if err != nil || count == 0 {
		return nil, err
	}
	status, err := check.Resolver().Status(ctx, projectkeys.TMDb)
	if err != nil {
		return nil, err
	}
	return []health.Issue{{Code: CodeTMDbTermsPurged, Severity: health.SeverityWarning, Subject: string(tmdb.SourceID),
		Args: map[string]any{"source": string(tmdb.SourceID), "count": count, "cause": termsPurgeCause(status)}}}, nil
}

// termsPurgeCause names why TMDb data could not be refreshed in time
// (08-metadata.md F3): no key, a rejected key, or otherwise unreachable.
func termsPurgeCause(status credentials.Status) string {
	switch {
	case status.Origin == credentials.OriginNone:
		return "source_disabled"
	case status.Validation == credentials.ValidationInvalid:
		return "key_revoked"
	}
	return "unreachable"
}
