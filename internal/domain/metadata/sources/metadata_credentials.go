package sources

import (
	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/credentials"
	"github.com/gpdl49/bonnyread/internal/platform/projectkeys"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
)

// Settings operates on metadata settings and uses the caller's audit transaction.
type Settings struct {
	resolver  func() *credentials.Resolver
	sources   *Sources
	audit     identity.AuditTransaction
	runHealth func(context.Context)
}

func NewSettings(resolver func() *credentials.Resolver, sources *Sources, audit identity.AuditTransaction, runHealth func(context.Context)) *Settings {
	return &Settings{resolver: resolver, sources: sources, audit: audit, runHealth: runHealth}
}

type CredentialStatus struct {
	Source       projectkeys.Source
	Attribution  projectkeys.Attribution
	Status       credentials.Status
	PINSupported bool
}

func (settings *Settings) Credentials(ctx context.Context) ([]CredentialStatus, error) {
	resolver := settings.resolver()
	result := make([]CredentialStatus, 0, len(projectkeys.Sources))
	for _, source := range projectkeys.Sources {
		status, err := readCredentialStatus(ctx, resolver, source)
		if err != nil {
			return nil, err
		}
		result = append(result, status)
	}
	return result, nil
}

func readCredentialStatus(ctx context.Context, resolver *credentials.Resolver, source projectkeys.Source) (CredentialStatus, error) {
	status, err := resolver.Status(ctx, source)
	if err != nil {
		return CredentialStatus{}, err
	}
	attribution, _ := projectkeys.AttributionFor(source)
	return CredentialStatus{Source: source, Attribution: attribution, Status: status, PINSupported: credentials.Supported(source, credentials.KindPIN)}, nil
}

type TestOutcome string

const (
	TestNotConfigured TestOutcome = "not_configured"
	TestOk            TestOutcome = "ok"
	TestRejected      TestOutcome = "rejected"
	TestUnreachable   TestOutcome = "unreachable"
)

type CredentialTest struct {
	Source    projectkeys.Source
	Outcome   TestOutcome
	Origin    credentials.Origin
	CheckedAt time.Time
}

var ErrNoCredentialTest = errors.New("metadata source has no credential test")

// OriginLabel is the credential origin used in status, events and audit rows.
func OriginLabel(origin credentials.Origin) string {
	switch origin {
	case credentials.OriginUser, credentials.OriginProject:
		return string(origin)
	default:
		return "none"
	}
}

func (settings *Settings) ReplaceCredential(ctx context.Context, key projectkeys.Source, kind credentials.Kind, secret string) (CredentialStatus, error) {
	err := settings.audit(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if err := credentials.SetUser(ctx, tx.Catalog, key, kind, secret); err != nil {
			return err
		}
		return metadataCredentialAudit(ctx, tx, audit, "updated", key, kind)
	})
	if err != nil {
		return CredentialStatus{}, err
	}
	settings.runHealth(ctx)
	return readCredentialStatus(ctx, settings.resolver(), key)
}

func (settings *Settings) DeleteCredential(ctx context.Context, key projectkeys.Source, kind credentials.Kind) error {
	changed := false
	err := settings.audit(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		removed, err := credentials.DeleteUser(ctx, tx.Catalog, key, kind)
		if err != nil {
			return err
		}
		if !removed {
			return nil
		}
		changed = true
		return metadataCredentialAudit(ctx, tx, audit, "deleted", key, kind)
	})
	if err == nil && changed {
		settings.runHealth(ctx)
	}
	return err
}

func metadataCredentialAudit(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, action string, source projectkeys.Source, kind credentials.Kind) error {
	if err := audit.Record(identity.AuditRecord{Action: "metadata_credential." + action, Outcome: auditevent.OutcomeOk,
		TargetType: "metadata_credential", TargetID: string(source) + ":" + string(kind)}); err != nil {
		return err
	}
	return tx.Publish(ctx, "health", eventCredentialChanged, map[string]string{
		"type": eventCredentialChanged, "source": string(source), "kind": string(kind), "action": action,
	})
}

func (settings *Settings) TestCredential(ctx context.Context, key projectkeys.Source) (CredentialTest, error) {
	if !projectkeys.Known(key) {
		return CredentialTest{}, credentials.ErrUnknownSource
	}
	var validate metadataValidator
	if settings.sources != nil {
		validate = settings.sources.validators[key]
	}
	if validate == nil {
		return CredentialTest{}, ErrNoCredentialTest
	}
	check, err := validate(ctx)
	if err != nil {
		return CredentialTest{}, err
	}
	checkedAt := time.Now().UTC().Truncate(time.Millisecond)
	result := CredentialTest{Source: key, Outcome: check.outcome, Origin: check.origin, CheckedAt: checkedAt}
	err = settings.audit(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		verdict := credentials.ValidationUnknown
		switch check.outcome {
		case TestOk:
			verdict = credentials.ValidationValid
		case TestRejected:
			verdict = credentials.ValidationInvalid
		}
		if verdict != credentials.ValidationUnknown {
			if _, err := credentials.RecordValidation(ctx, tx.Catalog, key, check.origin, check.key, verdict, checkedAt); err != nil {
				return err
			}
		}
		if err := audit.Record(identity.AuditRecord{Action: "metadata_credential.tested", Outcome: auditevent.OutcomeOk,
			TargetType: "metadata_credential", TargetID: string(key) + ":api_key",
			Diff: map[string]any{"outcome": string(check.outcome), "origin": OriginLabel(result.Origin)}}); err != nil {
			return err
		}
		return tx.Publish(ctx, "health", eventCredentialTested, map[string]string{
			"type": eventCredentialTested, "source": string(key), "origin": OriginLabel(result.Origin), "outcome": string(check.outcome),
		})
	})
	if err != nil {
		return CredentialTest{}, err
	}
	settings.runHealth(ctx)
	return result, nil
}
