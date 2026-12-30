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

// endpointError reports a safe diagnostic without retaining provider input.
func endpointError(operation string, cause error) error {
	var network net.Error
	switch {
	case errors.Is(cause, context.Canceled):
		return fmt.Errorf("%s: %w", operation, context.Canceled)
	case errors.Is(cause, context.DeadlineExceeded):
		return fmt.Errorf("%s: %w", operation, context.DeadlineExceeded)
	case errors.As(cause, &network) && network.Timeout():
		return errors.New(operation + ": timeout")
	default:
		return errors.New(operation)
	}
}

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
