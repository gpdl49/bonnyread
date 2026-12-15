package httpapi

import (
	"encoding/json"
	"fmt"

	"github.com/getkin/kin-openapi/openapi3"
)

const (
	// PermissionPublic marks operations that need no principal (API-006).
	PermissionPublic = "public"
	// PermissionAuthenticated is held by every authenticated principal.
	PermissionAuthenticated = "authenticated"
)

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
