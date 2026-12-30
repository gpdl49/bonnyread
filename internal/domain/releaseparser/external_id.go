package releaseparser

import "strings"

// NormalizeExternalID canonicalizes numeric provider references from indexers.
func NormalizeExternalID(provider, value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if provider == "imdb" {
		value = strings.TrimPrefix(value, "tt")
	}
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return ""
		}
	}
	value = strings.TrimLeft(value, "0")
	if value == "" {
		return ""
	}
	if provider == "imdb" {
		return "tt" + strings.Repeat("0", max(7-len(value), 0)) + value
	}
	return value
}
