package libraryscan

import "io/fs"

// An empty key disables identity-based rename matching.
func fileKey(fs.FileInfo) string { return "" }
