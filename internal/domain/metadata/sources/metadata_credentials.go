package app

import (
	"context"
	"errors"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/credentials"
	"github.com/gpdl49/bonnyread/internal/platform/projectkeys"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
)

// Metadata source credentials (MET-085, MET-086). Values are write-only;
// responses carry presence flags and the origin in use.

// Credentials returns the metadata credential resolver over the catalog,
// for the metadata source clients.
func (app *App) Credentials() *credentials.Resolver {
	return credentials.NewResolver(app.store.Catalog)
}

func (app *App) ListMetadataCredentials(ctx context.Context) (gen.MetadataCredentials, error) {
	resolver := app.Credentials()
	result := gen.MetadataCredentials{Sources: make([]gen.MetadataSourceCredentials, 0, len(projectkeys.Sources))}
	for _, source := range projectkeys.Sources {
		body, err := metadataSourceCredentials(ctx, resolver, source)
		if err != nil {
			return gen.MetadataCredentials{}, err
		}
		result.Sources = append(result.Sources, body)
	}
	return result, nil
}

func metadataSourceCredentials(ctx context.Context, resolver *credentials.Resolver, source projectkeys.Source) (gen.MetadataSourceCredentials, error) {
	status, err := resolver.Status(ctx, source)
	if err != nil {
		return gen.MetadataSourceCredentials{}, err
	}
	attribution, _ := projectkeys.AttributionFor(source)
	return gen.MetadataSourceCredentials{
		Source:          gen.MetadataCredentialSource(source),
		Attribution:     gen.MetadataAttribution{Name: attribution.Name, Url: attribution.URL, Notice: attribution.Notice},
		ProjectKey:      status.ProjectKey,
		UserKey:         status.UserKey,
		PinSupported:    credentials.Supported(source, credentials.KindPIN),
		Pin:             status.PIN,
		Origin:          originBody(status.Origin),
		Validation:      gen.MetadataCredentialValidation(status.Validation),
		LastValidatedAt: status.LastValidatedAt,
	}, nil
}

func (app *App) ReplaceMetadataCredential(ctx context.Context, source gen.MetadataCredentialSource, kind httpapi.MetadataCredentialKind, secret string) (gen.MetadataSourceCredentials, error) {
	key := projectkeys.Source(source)
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if err := credentials.SetUser(ctx, tx.Catalog, key, credentials.Kind(kind), secret); err != nil {
			return metadataCredentialProblem(err)
		}
		return metadataCredentialAudit(ctx, tx, audit, "updated", key, kind)
	})
	if err != nil {
		return gen.MetadataSourceCredentials{}, err
	}
	app.runMetadataHealth(ctx)
	return metadataSourceCredentials(ctx, app.Credentials(), key)
}

func (app *App) DeleteMetadataCredential(ctx context.Context, source gen.MetadataCredentialSource, kind httpapi.MetadataCredentialKind) error {
	key := projectkeys.Source(source)
	changed := false
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		removed, err := credentials.DeleteUser(ctx, tx.Catalog, key, credentials.Kind(kind))
		if err != nil {
			return metadataCredentialProblem(err)
		}
		if !removed {
			return nil
		}
		changed = true
		return metadataCredentialAudit(ctx, tx, audit, "deleted", key, kind)
	})
	if err == nil && changed {
		app.runMetadataHealth(ctx)
	}
	return err
}

// metadataCredentialAudit records the change without the value (IAM-092)
// and publishes it, so every node re-evaluates the degraded-source issue:
// a change resets the stored test verdict.
func metadataCredentialAudit(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, action string, source projectkeys.Source, kind httpapi.MetadataCredentialKind) error {
	if err := audit.Record(identity.AuditRecord{Action: "metadata_credential." + action, Outcome: auditevent.OutcomeOk,
		TargetType: "metadata_credential", TargetID: string(source) + ":" + string(kind)}); err != nil {
		return err
	}
	return tx.Publish(ctx, "health", eventCredentialChanged, map[string]string{
		"type": eventCredentialChanged, "source": string(source), "kind": string(kind), "action": action,
	})
}

func metadataCredentialProblem(err error) error {
	switch {
	case errors.Is(err, credentials.ErrUnknownSource):
		return problem(http.StatusNotFound, "not_found", "That metadata source has no credentials.")
	case errors.Is(err, credentials.ErrUnsupportedKind):
		return problem(http.StatusUnprocessableEntity, "validation_failed", "This metadata source does not take a PIN.")
	case errors.Is(err, credentials.ErrInvalidSecret):
		return problem(http.StatusUnprocessableEntity, "validation_failed", "Enter a value of printable characters, up to 1024 long.")
	default:
		return err
	}
}
