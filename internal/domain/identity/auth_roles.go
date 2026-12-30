package identity

import (
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// apiKeyPresets are the service-account presets of IAM-074.
var apiKeyPresets = map[APIKeyPreset][]string{
	Metrics:    {"metrics:read"},
	Automation: {"library:read", "library:execute", "activity:read", "request:create"},
}

// foldUsername compares usernames after NFKC case folding (IAM-013).
func FoldUsername(name string) string {
	return norm.NFKC.String(cases.Fold().String(norm.NFKC.String(name)))
}
