// Package discoverycontract contains the draft TV discovery models and server
// bindings for requesters. Only internal/requestapi registers them, and no
// server uses that.
package discoverycontract

//go:generate go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.9.0 -config oapi-codegen.yaml ../../../api/openapi/p1-request-discovery.yaml
