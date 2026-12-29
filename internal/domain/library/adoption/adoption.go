// Package libraryadoption discovers existing movies without changing their files.
// A folder with one movie owns all its subtitle, NFO and image sidecars,
// including those directly inside Subs and Subtitles. Samples, trailers and
// extras are excluded from the movie count. With several movies, the longest
// unique matching video stem owns a sidecar, and entries without an owner
// are reported as unassociated_sidecar. Subtitle suffixes carry a language
// tag and optional forced and HI/SDH flags in either case. All associations
// stay within the same folder and read-only root, with symlinks skipped.
package libraryadoption

import (
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// ErrUnsupported indicates that adoption safety checks are unavailable.
var ErrUnsupported = errors.New("safe library adoption is unavailable on this platform")

// LegacyRootID matches the ID persisted with adoptions before RootFolder.
func LegacyRootID(path string) string {
	digest := sha256.Sum256([]byte(path))
	return fmt.Sprintf("%x", digest[:16])
}

type RegisteredRoot struct {
	Path, ID       string
	Marker         uuid.UUID
	LegacyUnmarked bool
}

type Extra struct {
	Path            string
	Kind            string
	Managed         bool
	Language        string
	Forced          bool
	HearingImpaired bool
}

type Candidate struct {
	ID          string
	RootID      string
	Path        string
	Folder      string
	FileKey     string
	Size        int64
	Title       string
	Year        int
	Slot        string
	Match       string
	ExternalIDs []string
	Extras      []Extra
}

type Issue struct {
	RootID string
	Path   string
	Code   string
}

type Result struct {
	Candidates []Candidate
	Issues     []Issue
}
