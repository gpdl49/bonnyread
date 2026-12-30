package app

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/cooldown"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvassemble"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/platform/credentials"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/projectkeys"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
)

// Metadata source clients and their credential tests (MET-016, MET-085,
// MET-091, MET-098).

const (
	// metadataHealthCheckID raises metadata.source_degraded for a source
	// whose credential in use was rejected.
	metadataHealthCheckID = "metadata_sources"
	codeSourceDegraded    = "metadata.source_degraded"
	// eventCredentialTested and eventCredentialChanged re-run the check on
	// every node.
	eventCredentialTested  = "metadata.credential_tested"
	eventCredentialChanged = "metadata_credential.changed"
)

// metadataCheck is one credential test: the outcome, and the tested
// credential's origin and key (the key only matches the stored row; it is
// never logged or returned).
type metadataCheck struct {
	outcome gen.MetadataCredentialTestOutcome
	origin  credentials.Origin
	key     string
}

// metadataValidator tests the credential resolution uses now for one
// source. An error means the test could not run, not that the source
// rejected the credential. Register one per source in setupMetadata.
type metadataValidator func(ctx context.Context) (metadataCheck, error)

// setupMetadata builds the metadata source clients over the catalog's
// credential store and registers their credential tests.
func (app *App) setupMetadata(ctx context.Context, config Config) error {
	resolver := app.Credentials()
	app.metadataGates = map[metadata.SourceID]*cooldown.Gate{}
	for _, source := range []metadata.SourceID{tvdb.SourceID, tmdb.SourceID} {
		app.metadataGates[source] = &cooldown.Gate{Limiter: app.managed.RateLimiter, Source: source, Now: app.clock,
			OnCooldown: func(source metadata.SourceID, _ time.Duration) { metrics.ObserveMetadataCooldown(string(source)) }}
		if err := app.metadataGates[source].Register(ctx); err != nil {
			return err
		}
	}
	resolveProxy := settings.DefaultProxy(app.store.Catalog, settings.Metadata())
	client, err := tvdb.New(tvdb.Config{
		ResolveProxy: resolveProxy,
		Origin:       config.TVDBOrigin,
		Credentials:  tvdbCredentials(resolver),
		Tokens:       resolver.TVDBTokens(),
		Gate:         app.metadataGates[tvdb.SourceID],
	})
	if err != nil {
		return err
	}
	app.tvdb = client
	structure, err := tvassemble.NewTVDB(client)
	if err != nil {
		return err
	}
	app.tvAssembler, err = tvassemble.New(structure)
	if err != nil {
		return err
	}
	movies, err := tmdb.New(tmdb.Config{Origin: config.TMDbOrigin, Credentials: tmdbCredentials(resolver),
		Gate: app.metadataGates[tmdb.SourceID], ResolveProxy: resolveProxy})
	if err != nil {
		return err
	}
	app.tmdb = movies
	app.discoverer = metadata.NewCachedDiscoverer(movies, discoveryCacheEntries)
	app.metadataValidators = map[projectkeys.Source]metadataValidator{
		projectkeys.TVDB: app.validateTVDB,
		projectkeys.TMDb: app.validateTMDb,
	}
	return nil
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

func (app *App) validateTMDb(ctx context.Context) (metadataCheck, error) {
	resolved, err := app.Credentials().APIKey(ctx, projectkeys.TMDb)
	if errors.Is(err, credentials.ErrNoCredential) {
		return metadataCheck{outcome: gen.MetadataTestNotConfigured}, nil
	}
	if err != nil {
		return metadataCheck{}, err
	}
	check := metadataCheck{origin: resolved.Origin, key: resolved.Key}
	call, cancel := callContext(ctx)
	defer cancel()
	err = app.tmdb.Validate(call, resolved.Key)
	switch {
	case err == nil:
		check.outcome = gen.MetadataTestOk
	case isAuthError(err):
		check.outcome = gen.MetadataTestRejected
	case errors.Is(err, tmdb.ErrUnreachable), ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded):
		check.outcome = gen.MetadataTestUnreachable
	default:
		return metadataCheck{}, err
	}
	return check, nil
}

func (app *App) validateTVDB(ctx context.Context) (metadataCheck, error) {
	resolved, err := app.Credentials().TVDB(ctx)
	if errors.Is(err, credentials.ErrNoCredential) {
		return metadataCheck{outcome: gen.MetadataTestNotConfigured}, nil
	}
	if err != nil {
		return metadataCheck{}, err
	}
	check := metadataCheck{origin: resolved.Origin, key: resolved.APIKey}
	call, cancel := callContext(ctx)
	defer cancel()
	err = app.tvdb.Validate(call, tvdb.Credentials{APIKey: resolved.APIKey, PIN: resolved.PIN})
	switch {
	case err == nil:
		check.outcome = gen.MetadataTestOk
	case isAuthError(err):
		check.outcome = gen.MetadataTestRejected
	case errors.Is(err, tvdb.ErrUnreachable), ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded):
		check.outcome = gen.MetadataTestUnreachable
	default:
		return metadataCheck{}, err
	}
	return check, nil
}

func isAuthError(err error) bool {
	_, ok := errors.AsType[*metadata.AuthError](err)
	return ok
}

// TestMetadataCredential tests the credential source uses now (MET-091).
// A conclusive outcome is stored on the tested credential and re-evaluates
// the degraded-source health issue at once.
func (app *App) TestMetadataCredential(ctx context.Context, source gen.MetadataCredentialSource) (gen.MetadataCredentialTest, error) {
	key := projectkeys.Source(source)
	if !projectkeys.Known(key) {
		return gen.MetadataCredentialTest{}, problem(http.StatusNotFound, "not_found", "That metadata source has no credentials.")
	}
	validate := app.metadataValidators[key]
	if validate == nil {
		return gen.MetadataCredentialTest{}, problem(http.StatusNotImplemented, "not_implemented",
			"This metadata source has no credential test yet.")
	}
	check, err := validate(ctx)
	if err != nil {
		return gen.MetadataCredentialTest{}, err
	}
	checkedAt := time.Now().UTC().Truncate(time.Millisecond)
	result := gen.MetadataCredentialTest{Source: source, Outcome: check.outcome, Origin: originBody(check.origin), CheckedAt: checkedAt}
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		verdict := credentials.ValidationUnknown
		switch check.outcome {
		case gen.MetadataTestOk:
			verdict = credentials.ValidationValid
		case gen.MetadataTestRejected:
			verdict = credentials.ValidationInvalid
		}
		if verdict != credentials.ValidationUnknown {
			if _, err := credentials.RecordValidation(ctx, tx.Catalog, key, check.origin, check.key, verdict, checkedAt); err != nil {
				return err
			}
		}
		if err := audit.Record(identity.AuditRecord{Action: "metadata_credential.tested", Outcome: auditevent.OutcomeOk,
			TargetType: "metadata_credential", TargetID: string(key) + ":api_key",
			Diff: map[string]any{"outcome": string(check.outcome), "origin": string(result.Origin)}}); err != nil {
			return err
		}
		return tx.Publish(ctx, "health", eventCredentialTested, map[string]string{
			"type": eventCredentialTested, "source": string(key), "origin": string(result.Origin), "outcome": string(check.outcome),
		})
	})
	if err != nil {
		return gen.MetadataCredentialTest{}, err
	}
	app.runMetadataHealth(ctx)
	return result, nil
}

// runMetadataHealth re-evaluates the degraded-source issue now, so the
// caller sees it without the trigger delay. Other nodes follow the event.
func (app *App) runMetadataHealth(ctx context.Context) {
	if app.observability == nil {
		return
	}
	if err := app.observability.health.RunCheck(ctx, metadataHealthCheckID); err != nil && ctx.Err() == nil {
		slog.WarnContext(ctx, "Metadata source health check failed", "error", err)
	}
}

func originBody(origin credentials.Origin) gen.MetadataCredentialOrigin {
	switch origin {
	case credentials.OriginUser:
		return gen.MetadataCredentialOriginUser
	case credentials.OriginProject:
		return gen.MetadataCredentialOriginProject
	}
	return gen.MetadataCredentialOriginNone
}

// metadataSourceCheck raises metadata.source_degraded while the stored
// verdict for a source's credential in use is invalid (MET-091, MET-098).
// Replacing the key or PIN resets the verdict, and a passing test replaces
// it, either of which resolves the issue. It also raises the issue, with
// reason cooldown, while a source cools down for longer than an hour
// (MET-083, MET-098); the issue resolves when the cooldown ends.
type metadataSourceCheck struct{ app *App }

func (metadataSourceCheck) ID() string              { return metadataHealthCheckID }
func (metadataSourceCheck) Scope() health.Scope     { return health.ScopeCluster }
func (metadataSourceCheck) Interval() time.Duration { return 15 * time.Minute }
func (metadataSourceCheck) Triggers() []string {
	return []string{eventCredentialTested, eventCredentialChanged}
}

func (check metadataSourceCheck) Run(ctx context.Context) ([]health.Issue, error) {
	resolver := check.app.Credentials()
	var issues []health.Issue
	for _, source := range projectkeys.Sources {
		status, err := resolver.Status(ctx, source)
		if err != nil {
			return nil, err
		}
		if status.Validation != credentials.ValidationInvalid {
			continue
		}
		issues = append(issues, health.Issue{Code: codeSourceDegraded, Severity: health.SeverityError, Subject: string(source),
			Args: map[string]any{"source": string(source), "reason": "auth_failed", "origin": string(originBody(status.Origin))}})
	}
	for _, source := range []metadata.SourceID{tvdb.SourceID, tmdb.SourceID} {
		gate := check.app.metadataGates[source]
		if gate == nil || slices.ContainsFunc(issues, func(issue health.Issue) bool { return issue.Subject == string(source) }) {
			continue
		}
		left, reason, err := gate.CoolingDown(ctx)
		if err != nil {
			return nil, err
		}
		if left > longCooldown {
			issues = append(issues, health.Issue{Code: codeSourceDegraded, Severity: health.SeverityWarning, Subject: string(source),
				Args: map[string]any{"source": string(source), "reason": "cooldown", "detail": reason,
					"until": check.app.clock().Add(left).UTC().Format(time.RFC3339)}})
		}
	}
	return issues, nil
}

// longCooldown is the cooldown length that marks a source degraded (MET-098).
const longCooldown = time.Hour
