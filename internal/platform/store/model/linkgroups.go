package model

// LinkGroup is one alternative way to download a part of a DDL release
// (ACQ-153): every link in the group is needed, and the group covers
// Coverage. Groups with overlapping coverage are alternatives.
type LinkGroup struct {
	Coverage Coverage
	// Size is the advertised size in bytes, or zero when unknown.
	Size  int64
	Links []Link
}

// Coverage is the part of a release a group provides. Key names a sequence
// such as "issue" or "volume"; First..Last is the inclusive range within it.
// The zero Coverage is the whole release and overlaps every other coverage.
type Coverage struct {
	Key   string
	First int
	Last  int
}

// Whole reports whether c covers the whole release.
func (c Coverage) Whole() bool { return c == Coverage{} }

// Overlaps reports whether two coverages share any part of the release.
// Ranges in different sequences are treated as overlapping, because the
// relation between, say, volumes and issues is not known here.
func (c Coverage) Overlaps(other Coverage) bool {
	if c.Whole() || other.Whole() || c.Key != other.Key {
		return true
	}
	return c.First <= other.Last && other.First <= c.Last
}

// Link is one file or folder on a file host. Host names the host driver that
// can resolve it, such as "pixeldrain"; it is safe to show and log. URL may
// carry an access token and is secret.
type Link struct {
	Host string
	URL  Secret
}
