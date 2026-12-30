package sources

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/platform/credentials"
	"github.com/gpdl49/bonnyread/internal/platform/projectkeys"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

const (
	validationInterval = 24 * time.Hour
	validationRetry    = 15 * time.Minute
)

type validationRequest struct{}

// BackgroundReady reports whether the current credential can be used. An
// explicit or periodic credential test still runs while the source is blocked.
func (sources *Sources) BackgroundReady(ctx context.Context, source metadata.SourceID) (bool, error) {
	status, err := sources.resolver.Status(ctx, projectkeys.Source(source))
	return status.Origin != credentials.OriginNone && status.Validation != credentials.ValidationInvalid, err
}

type credentialGate struct {
	metadata.Gate
	sources *Sources
	source  metadata.SourceID
}

func (g credentialGate) Admit(ctx context.Context) error {
	if metadata.LaneOf(ctx) != metadata.LaneInteractive && ctx.Value(validationRequest{}) == nil {
		ready, err := g.sources.BackgroundReady(ctx, g.source)
		if err != nil {
			return err
		}
		if !ready {
			return &metadata.AuthError{Credential: metadata.CredentialRef{Source: g.source}}
		}
	}
	return g.Gate.Admit(ctx)
}

// ValidateDue is called by the serialized refresh planner. The persisted
// verdict blocks background work until replacement or a successful test.
func (sources *Sources) ValidateDue(ctx context.Context, db *store.Store) error {
	ctx = context.WithValue(metadata.WithLane(ctx, metadata.LaneRefresh), validationRequest{}, true)
	var errs []error
	for _, source := range projectkeys.Sources {
		if err := sources.validateDue(ctx, db, source); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (sources *Sources) validateDue(ctx context.Context, db *store.Store, source projectkeys.Source) error {
	status, err := sources.resolver.Status(ctx, source)
	if err != nil || status.Origin == credentials.OriginNone {
		return err
	}
	now := sources.now().UTC()
	if status.LastValidatedAt != nil && now.Sub(*status.LastValidatedAt) < validationInterval {
		return nil
	}
	repo := metadatarepo.New(db)
	key := "credential:" + string(source)
	state, err := repo.ChangeFeed(ctx, key)
	if err != nil {
		return err
	}
	if state.LastPolledAt != nil && now.Sub(*state.LastPolledAt) < validationRetry {
		return nil
	}
	check, err := sources.validators[source](ctx)
	if err != nil || check.outcome == TestUnreachable {
		return errors.Join(err, repo.SetChangeFeed(ctx, key, nil, now))
	}
	if check.outcome == TestNotConfigured {
		return nil
	}
	verdict := credentials.ValidationValid
	if check.outcome == TestRejected {
		verdict = credentials.ValidationInvalid
	}
	_, err = credentials.RecordValidation(ctx, db.Catalog, source, check.origin, check.key, verdict, now)
	return err
}

func (sources *Sources) recordRejection(ctx context.Context, source projectkeys.Source, origin credentials.Origin, key string) {
	if _, err := credentials.RecordValidation(ctx, sources.store().Catalog, source, origin, key, credentials.ValidationInvalid, sources.now()); err != nil {
		slog.WarnContext(ctx, "could not record metadata credential rejection", "source", source, "error", err)
	}
}
