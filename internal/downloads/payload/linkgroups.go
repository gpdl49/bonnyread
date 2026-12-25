package payload

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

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

func (c Coverage) validate() error {
	if c.Whole() {
		return nil
	}
	if strings.TrimSpace(c.Key) == "" || c.First < 0 || c.Last < c.First {
		return invalid(KindLinkGroups, "invalid coverage")
	}
	return nil
}

// Link is one file or folder on a file host. Host names the host driver that
// can resolve it, such as "pixeldrain"; it is safe to show and log. URL may
// carry an access token and is secret.
type Link struct {
	Host string
	URL  Secret
}

func (g LinkGroup) validate() error {
	if err := g.Coverage.validate(); err != nil {
		return err
	}
	if g.Size < 0 || len(g.Links) == 0 {
		return invalid(KindLinkGroups, "group needs links and a non-negative size")
	}
	for i, link := range g.Links {
		if err := link.validate(); err != nil {
			return fmt.Errorf("link %d: %w", i, err)
		}
	}
	return nil
}

func (l Link) validate() error {
	if !validHost(l.Host) {
		return invalid(KindLinkGroups, "invalid host name")
	}
	if !validHTTPURL(l.URL.Reveal()) {
		return invalid(KindLinkGroups, "link URL must be HTTP or HTTPS without user info")
	}
	return nil
}

// validHost accepts lower-case host driver names: letters, digits, '.', '-'.
func validHost(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	return !containsFunc(host, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '.' && r != '-'
	})
}

func validHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" &&
		u.User == nil && !strings.ContainsAny(raw, "\x00\r\n\t ")
}

func marshalSummary(p Payload) ([]byte, error) { return json.Marshal(summarise(p)) }
