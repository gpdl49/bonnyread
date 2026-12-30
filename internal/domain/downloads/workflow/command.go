package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

var ErrIdempotencyKeyReused = errors.New("idempotency_key_reused")

// Reply carries the exact command result stored for idempotent replay.
type Reply struct {
	Status   int
	Body     json.RawMessage
	Location string
	Replayed bool
}

// Command uses the key and hash resolved by its authorization and scope checks.
type Command struct {
	IdempotencyKey string
	RequestHash    string
	Apply          func(context.Context, *store.Tx, *identity.AuditSink) (Reply, error)
}

// RunCommand authorizes and scopes the command before checking for a replay.
// Its writes, the audit sink and the stored reply share one transaction.
func RunCommand(ctx context.Context, transact identity.AuditTransaction, prepare func(context.Context, *store.Tx) (Command, error)) (Reply, error) {
	var reply Reply
	var committedProblem error
	err := transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		command, err := prepare(ctx, tx)
		if err != nil {
			return err
		}
		if command.IdempotencyKey != "" {
			prior, err := tx.Catalog.Operation.Get(ctx, command.IdempotencyKey)
			switch {
			case err == nil && time.Since(prior.CreatedAt) < 24*time.Hour:
				if command.RequestHash != prior.RequestHash {
					return ErrIdempotencyKeyReused
				}
				reply = Reply{Status: prior.Status, Body: prior.Response, Location: prior.Location, Replayed: true}
				return nil
			case err == nil:
				if err := tx.Catalog.Operation.DeleteOneID(prior.ID).Exec(ctx); err != nil {
					return err
				}
			case !ent.IsNotFound(err):
				return err
			}
		}
		reply, err = command.Apply(ctx, tx, audit)
		if refusal, ok := commitGrabRefusal(err); ok {
			committedProblem = refusal
			return nil
		}
		if err != nil {
			return err
		}
		if command.IdempotencyKey != "" {
			return tx.Catalog.Operation.Create().SetID(command.IdempotencyKey).SetRequestHash(command.RequestHash).
				SetStatus(reply.Status).SetLocation(reply.Location).SetResponse(reply.Body).Exec(ctx)
		}
		return nil
	})
	if err == nil {
		err = committedProblem
	}
	return reply, err
}

// grabRefusal lets the operation commit an explainable decision while returning
// the normal HTTP problem to the caller.
type grabRefusal struct{ problem error }

func (r *grabRefusal) Error() string { return r.problem.Error() }
func (r *grabRefusal) Unwrap() error { return r.problem }

// CommitGrabRefusal commits the decision and returns the original problem to the caller.
func CommitGrabRefusal(problem error) error { return &grabRefusal{problem: problem} }

func commitGrabRefusal(err error) (error, bool) {
	var refused *grabRefusal
	if errors.As(err, &refused) {
		return refused.problem, true
	}
	return nil, false
}
