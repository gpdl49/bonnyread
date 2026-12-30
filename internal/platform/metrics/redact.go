package metrics

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"

	dto "github.com/prometheus/client_model/go"
	"google.golang.org/protobuf/proto"
)

// Marker replaces redacted values.
const Marker = "[REDACTED]"

// credentialPattern matches bearer credentials with the IAM-051 prefixes
// (device credentials brd_, API keys brk_).
var credentialPattern = regexp.MustCompile(`\bbr[dk]_[A-Za-z0-9_-]+`)

// Redactor scrubs the redaction set: configured secret values (connection
// keys) and credential-shaped tokens.
type Redactor struct {
	mu      sync.RWMutex
	secrets []string
}

// Secrets is the process redaction set. The app adds its configured keys.
var Secrets = &Redactor{}

// Add registers secret values. Values shorter than four bytes are ignored
// because replacing them would mangle ordinary text. URL-escaped forms
// are registered with their original value.
func (r *Redactor) Add(values ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, value := range values {
		if len(value) < 4 || slices.Contains(r.secrets, value) {
			continue
		}
		query := url.QueryEscape(value)
		for _, form := range [...]string{value, query, url.PathEscape(value), strings.ReplaceAll(query, "+", "%20")} {
			if !slices.Contains(r.secrets, form) {
				r.secrets = append(r.secrets, form)
			}
		}
	}
	// Longest first so a secret containing another is replaced whole.
	slices.SortFunc(r.secrets, func(a, b string) int { return len(b) - len(a) })
}

// String returns value with every redaction-set value replaced by Marker.
func (r *Redactor) String(value string) string {
	r.mu.RLock()
	for _, secret := range r.secrets {
		value = strings.ReplaceAll(value, secret, Marker)
	}
	r.mu.RUnlock()
	return credentialPattern.ReplaceAllString(value, Marker)
}

func (r *Redactor) family(in *dto.MetricFamily) *dto.MetricFamily {
	out := proto.Clone(in).(*dto.MetricFamily)
	if out.Help != nil {
		out.Help = proto.String(r.String(out.GetHelp()))
	}
	for _, metric := range out.Metric {
		for _, label := range metric.Label {
			label.Value = proto.String(r.String(label.GetValue()))
		}
	}
	return out
}
