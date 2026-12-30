package jobs

import (
	"regexp"
	"strings"
)

var (
	jobURL        = regexp.MustCompile("(?i)(?:https?|magnet|ftp)[:%][^[:space:]<>\\\"']+")
	jobCredential = regexp.MustCompile(`(?i)\b(?:authorization|bearer|basic|api[_ -]?key|x-api-key|passkey|password|passwd|secret|token|cookie|sig(?:nature)?)\b["']?\s*(?::|=|%3[dD]|\s)\s*["']?(?:bearer\s+|basic\s+)?[^\s,;"'&}]+`)
)

// Error strings may come from external clients; remove complete URLs and
// credential assignments in addition to the shared registered secret set.
func redactShapes(value string) string {
	value = jobURL.ReplaceAllString(value, "[redacted URL]")
	value = jobCredential.ReplaceAllString(value, "[redacted credential]")
	const limit = 512
	runes := []rune(strings.ToValidUTF8(value, "�"))
	if len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return string(runes)
}
