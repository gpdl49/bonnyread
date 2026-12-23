// Package openapi embeds the joined staged request contract, which is not
// published. A server that does not import it contains none of its operations.
package openapi

import _ "embed"

//go:generate go run ./internal/joinstaged p1-staged.yaml

// Staged is p1-staged.yaml, the join of StagedSources.
//
//go:embed p1-staged.yaml
var Staged []byte
