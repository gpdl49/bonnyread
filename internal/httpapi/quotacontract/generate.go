// Package quotacontract contains the draft IAM-084 response models and server
// bindings. Only internal/requestapi registers them, and no server uses that.
package quotacontract

//go:generate go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.9.0 -config oapi-codegen.yaml ../../../api/openapi/p1-request-quotas.yaml
