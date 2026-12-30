package oidc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
)

// endpointFailure keeps an underlying error available to callers without
// rendering transport or parser diagnostics that can quote provider data.
type endpointFailure struct {
	operation string
	cause     error
}

func (e endpointFailure) Error() string {
	var network net.Error
	switch {
	case errors.Is(e.cause, context.Canceled):
		return e.operation + ": canceled"
	case errors.Is(e.cause, context.DeadlineExceeded), errors.As(e.cause, &network) && network.Timeout():
		return e.operation + ": timeout"
	default:
		return e.operation
	}
}

func (e endpointFailure) Unwrap() error { return e.cause }

func tokenEndpointError(resp *http.Response) error {
	var body struct {
		Code string `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&body) == nil {
		// Providers control the entire response, including the error code.
		// Only standardized codes are safe to use as diagnostics.
		switch body.Code {
		case "invalid_request", "invalid_client", "invalid_grant", "unauthorized_client",
			"unsupported_grant_type", "invalid_scope", "server_error", "temporarily_unavailable":
			return fmt.Errorf("%w: token endpoint returned HTTP %d (%s)", ErrInvalidToken, resp.StatusCode, body.Code)
		}
	}
	return fmt.Errorf("%w: token endpoint returned HTTP %d", ErrInvalidToken, resp.StatusCode)
}
