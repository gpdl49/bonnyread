// Package health runs health checks and stores their results (PLT-091–093).
//
// A check reports the issues it currently sees. The runner merges them into
// health_issue rows in one transaction and publishes a durable health.failed
// or health.restored event for each transition: a new issue, a severity
// change or a resolution. Clients key on the stable code and args; there is
// no message text to parse.
package health

import (
	"context"
	"time"
)

// Scope says whether a check describes the whole deployment or one node.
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

func (s Severity) rank() int {
	switch s {
	case SeverityError:
		return 3
	case SeverityWarning:
		return 2
	case SeverityInfo:
		return 1
	}
	return 0
}

// Issue is one condition a check currently reports. Code is stable and
// machine-readable; Subject identifies what the issue is about within the
// check (for example a root path). Args carries structured detail.
type Issue struct {
	Code     string
	Severity Severity
	Subject  string
	Args     map[string]any
	DocsURL  string
}

// Check is one registered health probe (PLT-091).
type Check interface {
	ID() string
	Scope() Scope
	// Triggers lists durable event types that enqueue this check (PLT-093).
	Triggers() []string
	Interval() time.Duration
	Run(context.Context) ([]Issue, error)
}

// DocsURL is the documentation link stored with issues that do not set one.
func DocsURL(code string) string {
	return "https://bonnyread.dev/health/" + code
}
