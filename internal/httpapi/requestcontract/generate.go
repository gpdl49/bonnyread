// Package requestcontract contains the planned P1 request API wire types and
// server bindings. Only internal/requestapi registers them, and no server uses that: the first-live
// server and its embedded OpenAPI document are generated separately.
package requestcontract

//go:generate go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.9.0 -config oapi-codegen.yaml ../../../api/openapi/p1-requests.yaml
