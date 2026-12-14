package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/getkin/kin-openapi/openapi3"
)

const (
	// PermissionPublic marks operations that need no principal (API-006).
	PermissionPublic = "public"
	// PermissionAuthenticated is held by every authenticated principal.
	PermissionAuthenticated = "authenticated"
)

// CredentialKind names how a request authenticated (IAM-050).
type CredentialKind string

// CredentialSession is the browser session cookie. API keys (brk_) and
// device credentials (brd_) add their own kinds with their security schemes.
const CredentialSession CredentialKind = "session"

// Credential is the authenticated credential of a request. Value is secret.
type Credential struct {
	Kind  CredentialKind
	Value string
}

// Authorizer is the single authorisation entry point for contract
// operations (IAM-060, API-031). The router calls it after authentication
// with the operation's x-permission; handlers never check permissions.
// Return nil to allow, a *Problem with status 403 and code forbidden to deny,
// and any other error for a failure.
//
// A backend without an Authorizer treats every authenticated session as the
// first-live Owner, which holds every permission (IAM-072).
type Authorizer interface {
	Authorize(context.Context, Credential, string) error
}

// operationPermission reads x-permission from the embedded contract.
func operationPermission(operation *openapi3.Operation) (string, error) {
	raw, ok := operation.Extensions["x-permission"]
	if !ok {
		return "", fmt.Errorf("httpapi: operation %q has no x-permission", operation.OperationID)
	}
	var permission string
	switch value := raw.(type) {
	case string:
		permission = value
	case json.RawMessage:
		if err := json.Unmarshal(value, &permission); err != nil {
			return "", fmt.Errorf("httpapi: operation %q x-permission: %w", operation.OperationID, err)
		}
	default:
		return "", fmt.Errorf("httpapi: operation %q x-permission has type %T", operation.OperationID, raw)
	}
	if permission == "" {
		return "", fmt.Errorf("httpapi: operation %q has an empty x-permission", operation.OperationID)
	}
	if permission == PermissionPublic && (operation.Security == nil || len(*operation.Security) != 0) {
		return "", fmt.Errorf("httpapi: public operation %q must declare security: []", operation.OperationID)
	}
	return permission, nil
}

// authorize applies the operation's permission to the request credential.
func (s *server) authorize(ctx context.Context, credential Credential, permission string) error {
	if permission == PermissionPublic {
		return nil
	}
	if credential.Value == "" {
		return &Problem{Status: 401, Code: "unauthenticated", Detail: "A valid session is required."}
	}
	authorizer, ok := s.backend.(Authorizer)
	if !ok {
		return nil
	}
	err := authorizer.Authorize(ctx, credential, permission)
	var problem *Problem
	if errors.As(err, &problem) && problem != nil && problem.Status == 403 {
		return &Problem{Status: 403, Code: "forbidden", Detail: "This credential lacks the required permission."}
	}
	return err
}
