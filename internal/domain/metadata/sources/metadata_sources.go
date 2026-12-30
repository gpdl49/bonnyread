package sources

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/ratelimit"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/cooldown"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvassemble"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/platform/credentials"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/projectkeys"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// Metadata source clients and their credential tests (MET-016, MET-085,
// MET-091, MET-098).

const (
	// SourceCheckID raises metadata.source_degraded for a source
	// whose credential in use was rejected.
	SourceCheckID      = "metadata_sources"
	CodeSourceDegraded = "metadata.source_degraded"
	// eventCredentialTested and eventCredentialChanged re-run the check on
	// every node.
	eventCredentialTested  = "metadata.credential_tested"
	eventCredentialChanged = "metadata_credential.changed"
)

// metadataCheck is one credential test: the outcome, and the tested
// credential's origin and key (the key only matches the stored row; it is
// never logged or returned).
type metadataCheck struct {
	outcome TestOutcome
	origin  credentials.Origin
	key     string
}

// metadataValidator tests the credential resolution uses now for one
// source. An error means the test could not run, not that the source
// rejected the credential. Register one per source in setupMetadata.
type metadataValidator func(ctx context.Context) (metadataCheck, error)

const discoveryCacheEntries = 1024

type Origins struct {
	TVDB, TMDb string
}

// Sources owns the configured metadata clients, shared cooldown gates and node-local discovery cache.
type Sources struct {
	resolver   *credentials.Resolver
	store      func() *store.Store
	now        func() time.Time
	tvdb       *tvdb.Client
	tmdb       *tmdb.Client
	assembler  *tvassemble.Assembler
	discoverer metadata.Discoverer
	gates      map[metadata.SourceID]*cooldown.Gate
	validators map[projectkeys.Source]metadataValidator
}

func (sources *Sources) TVDB() *tvdb.Client {
	if sources == nil {
		return nil
	}
	return sources.tvdb
}

func (sources *Sources) TMDb() *tmdb.Client {
	if sources == nil {
		return nil
	}
	return sources.tmdb
}

func (sources *Sources) Assembler() *tvassemble.Assembler {
	if sources == nil {
		return nil
	}
	return sources.assembler
}

func (sources *Sources) Gate(source metadata.SourceID) *cooldown.Gate {
	if sources == nil {
		return nil
	}
	return sources.gates[source]
}

func (sources *Sources) CloseIdleConnections() {
	if client := sources.TVDB(); client != nil {
		client.CloseIdleConnections()
	}
	if client := sources.TMDb(); client != nil {
		client.CloseIdleConnections()
	}
}

// New builds the metadata source clients over the catalog's
// credential store and registers their credential tests.
func New(ctx context.Context, resolver *credentials.Resolver, proxy httpx.ProxyResolver, limiter func() *ratelimit.Limiter, now func() time.Time, origins Origins, db func() *store.Store) (*Sources, error) {
	sources := &Sources{resolver: resolver, store: db, now: now, gates: map[metadata.SourceID]*cooldown.Gate{}}
	for _, source := range []metadata.SourceID{tvdb.SourceID, tmdb.SourceID} {
		sources.gates[source] = &cooldown.Gate{Limiter: limiter, Source: source, Now: now,
			OnCooldown: func(source metadata.SourceID, _ time.Duration) { metrics.ObserveMetadataCooldown(string(source)) }}
		if err := sources.gates[source].Register(ctx); err != nil {
			return sources, err
		}
	}
	client, err := tvdb.New(tvdb.Config{
		ResolveProxy: proxy,
		Origin:       origins.TVDB,
		Credentials:  tvdbCredentials(resolver),
		Tokens:       resolver.TVDBTokens(),
		Gate:         credentialGate{Gate: sources.gates[tvdb.SourceID], sources: sources, source: tvdb.SourceID},
		Rejected: func(ctx context.Context, rejected tvdb.Credentials) {
			active, err := resolver.TVDB(ctx)
			if err == nil && rejected.APIKey == active.APIKey && rejected.PIN == active.PIN {
				sources.recordRejection(ctx, projectkeys.TVDB, active.Origin, active.APIKey)
			}
		},
	})
	if err != nil {
		return sources, err
	}
	sources.tvdb = client
	structure, err := tvassemble.NewTVDB(client)
	if err != nil {
		return sources, err
	}
	sources.assembler, err = tvassemble.New(structure)
	if err != nil {
		return sources, err
	}
	movies, err := tmdb.New(tmdb.Config{Origin: origins.TMDb, Credentials: tmdbCredentials(resolver),
		Gate: credentialGate{Gate: sources.gates[tmdb.SourceID], sources: sources, source: tmdb.SourceID}, ResolveProxy: proxy, Now: now,
		Rejected: func(ctx context.Context, token string) {
			active, err := resolver.APIKey(ctx, projectkeys.TMDb)
			if err == nil && token == active.Key {
				sources.recordRejection(ctx, projectkeys.TMDb, active.Origin, active.Key)
			}
		}})
	if err != nil {
		return sources, err
	}
	sources.tmdb = movies
	sources.discoverer = metadata.NewCachedDiscoverer(movies, discoveryCacheEntries)
	sources.validators = map[projectkeys.Source]metadataValidator{
		projectkeys.TVDB: func(ctx context.Context) (metadataCheck, error) { return sources.validateTVDB(ctx, resolver) },
		projectkeys.TMDb: func(ctx context.Context) (metadataCheck, error) { return sources.validateTMDb(ctx, resolver) },
	}
	return sources, nil
}

// tvdbCredentials adapts the resolver to the client. With no credential the
// client gets an empty key, which it reports as an AuthError without
// contacting TheTVDB.
func tvdbCredentials(resolver *credentials.Resolver) tvdb.CredentialFunc {
	return func(ctx context.Context) (tvdb.Credentials, error) {
		resolved, err := resolver.TVDB(ctx)
		if errors.Is(err, credentials.ErrNoCredential) {
			return tvdb.Credentials{}, nil
		}
		if err != nil {
			return tvdb.Credentials{}, err
		}
		return tvdb.Credentials{APIKey: resolved.APIKey, PIN: resolved.PIN}, nil
	}
}

// tmdbCredentials adapts the resolver to the TMDb client. With no
// credential the client reports an AuthError without contacting TMDb.
func tmdbCredentials(resolver *credentials.Resolver) tmdb.CredentialFunc {
	return func(ctx context.Context) (string, error) {
		resolved, err := resolver.APIKey(ctx, projectkeys.TMDb)
		if errors.Is(err, credentials.ErrNoCredential) {
			return "", nil
		}
		return resolved.Key, err
	}
}

func (sources *Sources) validateTMDb(ctx context.Context, resolver *credentials.Resolver) (metadataCheck, error) {
	resolved, err := resolver.APIKey(ctx, projectkeys.TMDb)
	if errors.Is(err, credentials.ErrNoCredential) {
		return metadataCheck{outcome: TestNotConfigured}, nil
	}
	if err != nil {
		return metadataCheck{}, err
	}
	check := metadataCheck{origin: resolved.Origin, key: resolved.Key}
	call, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	err = sources.tmdb.Validate(call, resolved.Key)
	switch {
	case err == nil:
		check.outcome = TestOk
	case isAuthError(err):
		check.outcome = TestRejected
	case errors.Is(err, tmdb.ErrUnreachable), ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded):
		check.outcome = TestUnreachable
	default:
		return metadataCheck{}, err
	}
	return check, nil
}

func (sources *Sources) validateTVDB(ctx context.Context, resolver *credentials.Resolver) (metadataCheck, error) {
	resolved, err := resolver.TVDB(ctx)
	if errors.Is(err, credentials.ErrNoCredential) {
		return metadataCheck{outcome: TestNotConfigured}, nil
	}
	if err != nil {
		return metadataCheck{}, err
	}
	check := metadataCheck{origin: resolved.Origin, key: resolved.APIKey}
	call, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	err = sources.tvdb.Validate(call, tvdb.Credentials{APIKey: resolved.APIKey, PIN: resolved.PIN})
	switch {
	case err == nil:
		check.outcome = TestOk
	case isAuthError(err):
		check.outcome = TestRejected
	case errors.Is(err, tvdb.ErrUnreachable), ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded):
		check.outcome = TestUnreachable
	default:
		return metadataCheck{}, err
	}
	return check, nil
}

func isAuthError(err error) bool {
	_, ok := errors.AsType[*metadata.AuthError](err)
	return ok
}

// metadataSourceCheck raises metadata.source_degraded while the stored
// verdict for a source's credential in use is invalid (MET-091, MET-098).
// Replacing the key or PIN resets the verdict, and a passing test replaces
// it, either of which resolves the issue. It also raises the issue, with
// reason cooldown, while a source cools down for longer than an hour
// (MET-083, MET-098); the issue resolves when the cooldown ends.
type SourceCheck struct {
	Resolver func() *credentials.Resolver
	Sources  *Sources
	Now      func() time.Time
}

func (SourceCheck) ID() string              { return SourceCheckID }
func (SourceCheck) Scope() health.Scope     { return health.ScopeCluster }
func (SourceCheck) Interval() time.Duration { return 15 * time.Minute }
func (SourceCheck) Triggers() []string {
	return []string{eventCredentialTested, eventCredentialChanged}
}

func (check SourceCheck) Run(ctx context.Context) ([]health.Issue, error) {
	resolver := check.Resolver()
	var issues []health.Issue
	for _, source := range projectkeys.Sources {
		status, err := resolver.Status(ctx, source)
		if err != nil {
			return nil, err
		}
		if status.Validation != credentials.ValidationInvalid {
			continue
		}
		issues = append(issues, health.Issue{Code: CodeSourceDegraded, Severity: health.SeverityError, Subject: string(source),
			Args: map[string]any{"source": string(source), "reason": "auth_failed", "origin": OriginLabel(status.Origin)}})
	}
	for _, source := range []metadata.SourceID{tvdb.SourceID, tmdb.SourceID} {
		gate := check.Sources.Gate(source)
		if gate == nil || slices.ContainsFunc(issues, func(issue health.Issue) bool { return issue.Subject == string(source) }) {
			continue
		}
		left, reason, err := gate.CoolingDown(ctx)
		if err != nil {
			return nil, err
		}
		if left > longCooldown {
			issues = append(issues, health.Issue{Code: CodeSourceDegraded, Severity: health.SeverityWarning, Subject: string(source),
				Args: map[string]any{"source": string(source), "reason": "cooldown", "detail": reason,
					"until": check.Now().Add(left).UTC().Format(time.RFC3339)}})
		}
	}
	return issues, nil
}

// longCooldown is the cooldown length that marks a source degraded (MET-098).
const longCooldown = time.Hour
