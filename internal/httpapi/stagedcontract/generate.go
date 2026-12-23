// Package stagedcontract contains the models and server bindings of the joined
// staged request contract (api/openapi/p1-staged.yaml). Only internal/requestapi
// registers them, and only the stagedrequests build of cmd/bonnyread uses that.
package stagedcontract

//go:generate go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.9.0 -config oapi-codegen.yaml ../../../api/openapi/p1-staged.yaml
