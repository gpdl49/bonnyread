// Package stagedcontract contains the models and server bindings of the joined
// request contract (api/openapi/p1-staged.yaml). internal/requestapi registers
// them in the handler that cmd/bonnyread serves.
package stagedcontract

//go:generate go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.9.0 -config oapi-codegen.yaml ../../../api/openapi/p1-staged.yaml
