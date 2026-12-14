// Package health implements PLT-091 health checks and issue storage.
package health

import (
	"context"
	"encoding/json"
	"time"
)

type Scope int

const (
	ScopeCluster Scope = iota
	ScopeNode
)

type Severity string

const (
	SeverityInfo    Severity = "info"
	SeverityWarning Severity = "warning"
	SeverityError   Severity = "error"
)

// Issue is a single raised condition from a check run.
type Issue struct {
	Code     string
	Severity Severity
	Subject  string
	Args     json.RawMessage
	DocsURL  string
}

// Check is one registered health probe (PLT-091).
type Check interface {
	ID() string
	Scope() Scope
	Triggers() []string
	Interval() time.Duration
	Run(context.Context) ([]Issue, error)
}