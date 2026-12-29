// Package projectkeys holds the API keys the Bonnyread project registered
// with metadata sources (MET-086, design/metadata-and-subtitles.md §A10).
//
// The keys are injected only at build time with -ldflags -X (see
// scripts/build-ldflags); a source build without them has none, and the
// operator supplies their own key instead (MET-085). The package never logs,
// formats or serves a key. Callers outside internal/platform/credentials use Has and
// Attribution; only the credential resolver reads a key with Key.
package projectkeys

// Build-time values. Set only by the linker, for example
//
//	-X github.com/gpdl49/bonnyread/internal/platform/projectkeys.tvdb=…
//
// Keep them unexported so no other package can read or overwrite them.
var (
	tvdb string
	tmdb string
)

// Source identifies a metadata source that can have a project key. The
// values match the metadata source IDs of §A3.
type Source string

const (
	TVDB Source = "tvdb"
	TMDb Source = "tmdb"
)

// Sources lists every source with a project key slot, in display order.
var Sources = []Source{TVDB, TMDb}

// Attribution is the credit a source's terms require wherever its data or
// key is shown (§A11, MET-094). It carries no key material.
type Attribution struct {
	Name   string
	URL    string
	Notice string
}

var attributions = map[Source]Attribution{
	// TVDB's terms require a direct link to TheTVDB.com for users who view
	// its metadata.
	TVDB: {Name: "TheTVDB", URL: "https://thetvdb.com", Notice: "Metadata provided by TheTVDB."},
	// TMDb requires its logo and this exact notice (MET-094).
	TMDb: {Name: "TMDB", URL: "https://www.themoviedb.org",
		Notice: "This product uses the TMDB API but is not endorsed or certified by TMDB."},
}

// Known reports whether source has a project key slot.
func Known(source Source) bool {
	_, ok := attributions[source]
	return ok
}

// Has reports whether this build carries a project key for source.
func Has(source Source) bool { return value(source) != "" }

// AttributionFor returns the source's attribution, and false for an unknown
// source.
func AttributionFor(source Source) (Attribution, bool) {
	attribution, ok := attributions[source]
	return attribution, ok
}

// Key returns the project key for source, and false when this build has
// none. Only internal/platform/credentials may call it (enforced by a test): every
// other caller asks the credential resolver, which applies user overrides.
func Key(source Source) (string, bool) {
	key := value(source)
	return key, key != ""
}

func value(source Source) string {
	switch source {
	case TVDB:
		return tvdb
	case TMDb:
		return tmdb
	default:
		return ""
	}
}
