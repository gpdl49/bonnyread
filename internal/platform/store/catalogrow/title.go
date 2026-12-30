package catalogrow

import (
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// CleanTitle normalizes catalogue titles for matching.
func CleanTitle(value string) string {
	return strings.Join(strings.Fields(norm.NFKC.String(cases.Fold().String(value))), " ")
}
