// Package api embeds the published contract, api/openapi.yaml: the bundle of
// api/openapi/first-live.yaml that ./scripts/check-api writes. The server
// validates against it and returns it from GET /api/v1/openapi.json.
package api

import _ "embed"

//go:embed openapi.yaml
var OpenAPI []byte
