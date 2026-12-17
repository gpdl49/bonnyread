package app

import (
	"context"
	"errors"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/credentials"
	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/projectkeys"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent/auditevent"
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
	origin := gen.MetadataCredentialOriginNone
	switch status.Origin {
	case credentials.OriginUser:
		origin = gen.MetadataCredentialOriginUser
	case credentials.OriginProject:
		origin = gen.MetadataCredentialOriginProject
	}
	return gen.MetadataSourceCredentials{
		Source:       gen.MetadataCredentialSource(source),
		Attribution:  gen.MetadataAttribution{Name: attribution.Name, Url: attribution.URL, Notice: attribution.Notice},
		ProjectKey:   status.ProjectKey,
		UserKey:      status.UserKey,
		PinSupported: credentials.Supported(source, credentials.KindPIN),
		Pin:          status.PIN,
		Origin:       origin,
	}, nil
}

func (app *App) ReplaceMetadataCredential(ctx context.Context, source gen.MetadataCredentialSource, kind httpapi.MetadataCredentialKind, secret string) (gen.MetadataSourceCredentials, error) {
	key := projectkeys.Source(source)
	err := app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		if err := credentials.SetUser(ctx, tx.Catalog, key, credentials.Kind(kind), secret); err != nil {
			return metadataCredentialProblem(err)
		}
		return metadataCredentialAudit(audit, "updated", key, kind)
	})
	if err != nil {
		return gen.MetadataSourceCredentials{}, err
	}
	return metadataSourceCredentials(ctx, app.Credentials(), key)
}

func (app *App) DeleteMetadataCredential(ctx context.Context, source gen.MetadataCredentialSource, kind httpapi.MetadataCredentialKind) error {
	key := projectkeys.Source(source)
	return app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		removed, err := credentials.DeleteUser(ctx, tx.Catalog, key, credentials.Kind(kind))
		if err != nil {
			return metadataCredentialProblem(err)
		}
		if !removed {
			return nil
		}
		return metadataCredentialAudit(audit, "deleted", key, kind)
	})
}

// metadataCredentialAudit records the change without the value (IAM-092).
func metadataCredentialAudit(audit *auditLog, action string, source projectkeys.Source, kind httpapi.MetadataCredentialKind) error {
	return audit.record(auditRecord{action: "metadata_credential." + action, outcome: auditevent.OutcomeOk,
		targetType: "metadata_credential", targetID: string(source) + ":" + string(kind)})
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
