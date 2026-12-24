// Package openapi embeds the joined request contract (p1-staged.yaml), which
// cmd/bonnyread serves next to first-live and api/openapi.yaml publishes.
package openapi

import _ "embed"

//go:generate go run ./internal/joinstaged p1-staged.yaml

// Staged is p1-staged.yaml, the join of StagedSources.
//
//go:embed p1-staged.yaml
var Staged []byte
