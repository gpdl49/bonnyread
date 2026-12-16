package httpx

import (
	"net/url"
	"slices"
	"strings"
)

// Redactor scrubs configured secrets from parsed values before a caller stores
// or displays them. Read and parse the original response bytes first.
func Redactor(secrets ...string) func(string) string {
	var forms []string
	for _, secret := range secrets {
		if secret != "" {
			forms = append(forms, secret, url.QueryEscape(secret), url.PathEscape(secret))
		}
	}
	slices.SortFunc(forms, func(a, b string) int { return len(b) - len(a) })
	pairs := make([]string, 0, 2*len(forms))
	for _, form := range forms {
		pairs = append(pairs, form, "[redacted]")
	}
	return strings.NewReplacer(pairs...).Replace
}
