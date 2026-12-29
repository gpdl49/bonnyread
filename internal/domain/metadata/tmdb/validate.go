package tmdb

import (
	"context"
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

// ErrUnreachable wraps a credential check that produced no verdict: a
// transport failure, a throttled or failing upstream, or a malformed reply.
// An *metadata.AuthError is a verdict, not this.
var ErrUnreachable = errors.New("TMDb is unreachable")

type unreachableError struct{ cause error }

func (e *unreachableError) Error() string   { return "TMDb is unreachable: " + e.cause.Error() }
func (e *unreachableError) Unwrap() []error { return []error{ErrUnreachable, e.cause} }

// Validate checks token against TMDb's authentication endpoint without
// using the configured credential provider. It returns nil when TMDb
// accepted the token, an *metadata.AuthError when it rejected it, and an
// error matching ErrUnreachable when there was no verdict.
func (c *Client) Validate(ctx context.Context, token string) error {
	if token == "" {
		return &metadata.AuthError{Credential: metadata.CredentialRef{Source: SourceID}}
	}
	var reply struct {
		Success bool `json:"success"`
	}
	_, err := c.send(ctx, token, "/authentication", nil, metadata.Validators{}, &reply)
	if _, ok := errors.AsType[*metadata.AuthError](err); ok {
		return err
	}
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		return &unreachableError{cause: err}
	}
	if !reply.Success {
		return &metadata.AuthError{Credential: metadata.CredentialRef{Source: SourceID}}
	}
	return nil
}
