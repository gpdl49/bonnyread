package pathmap

import (
	"path/filepath"
	"strings"
)

// Within reports whether child resolves lexically under parent or names parent itself.
func Within(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
