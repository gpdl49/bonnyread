// Package native holds the shared contract for native tracker drivers
// (03-acquisition §2.3, ACQ-014 to ACQ-016). Each tracker lives in its own
// subpackage and exports a Driver; package drivers lists them.
//
// Drivers are written from public API documentation and recorded fixtures,
// never by translating C# from Prowlarr, Jackett or the Arr apps (D5). No
// driver has been validated against a live account: every one is
// fixture-only until an account is available.
package native

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Doer sends one HTTP request through the indexer's tracker HTTP client, so
// the shared egress, proxy and solver apply (ACQ-114).
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Setting describes one user setting. Secret settings are write-only: the API
// returns only their names (ACQ-062).
type Setting struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Help     string `json:"help,omitempty"`
	Secret   bool   `json:"secret"`
	Required bool   `json:"required"`
}

// Config is what a driver needs to build a tracker client for one indexer.
type Config struct {
	Base     *url.URL
	Settings map[string]string
	HTTP     Doer
	// Session persists a login token in the database, so any node can reuse
	// it (ACQ-011). Nil keeps tokens for the tracker's lifetime only.
	Session SessionStore
}

// Session is a stored login token.
type Session struct {
	Token   string
	Expires time.Time
}

// SessionStore loads and saves an indexer's login token. The store binds the
// token to the driver, base URL and settings it was obtained with.
type SessionStore interface {
	Load(ctx context.Context) (Session, bool, error)
	Save(ctx context.Context, session Session) error
}

// Tracker is a stateless client for one indexer (ACQ-011). Query takes the
// Newznab-style values the acquisition planner builds (t, q, imdbid, tmdbid,
// tvdbid, season, ep, year, cat) and returns normalized releases; titles are
// passed through unparsed (ACQ-012). Fetch returns .torrent bytes or a magnet
// URI for a Release.Download value.
type Tracker interface {
	Query(ctx context.Context, values url.Values, offset, limit int) (acquisition.Page, error)
	Fetch(ctx context.Context, download string) ([]byte, error)
	Test(ctx context.Context) error
}

// Driver describes one native tracker driver.
type Driver struct {
	ID      string
	Name    string
	BaseURL string
	// Hosts are the only hosts the driver sends credentials to. The
	// configured base URL's host is always allowed.
	Hosts []string
	// Supersedes lists the Cardigann definition ids this driver replaces
	// (ACQ-015).
	Supersedes []string
	Settings   []Setting
	Caps       acquisition.Caps
	// RequestDelay is the minimum spacing between requests (ACQ-064).
	RequestDelay time.Duration
	// Assumptions lists API details taken from documentation or other
	// clients that no live request has confirmed.
	Assumptions []string
	New         func(Config) (Tracker, error)
}

// DefaultRequestDelay is the spacing for natives without their own (ACQ-064).
const DefaultRequestDelay = 2 * time.Second

// Delay returns the driver's request spacing.
func (d *Driver) Delay() time.Duration {
	if d.RequestDelay > 0 {
		return d.RequestDelay
	}
	return DefaultRequestDelay
}

// Validate checks settings against the driver's declared settings.
func (d *Driver) Validate(settings map[string]string) error {
	for name := range settings {
		if !slices.ContainsFunc(d.Settings, func(s Setting) bool { return s.Name == name }) {
			return fmt.Errorf("%s has no setting named %q", d.Name, name)
		}
	}
	for _, s := range d.Settings {
		if s.Required && strings.TrimSpace(settings[s.Name]) == "" {
			return fmt.Errorf("enter %s", s.Label)
		}
	}
	return nil
}

// Secrets returns the stored values of secret settings, for redaction.
func (d *Driver) Secrets(settings map[string]string) []string {
	var values []string
	for _, s := range d.Settings {
		if s.Secret && settings[s.Name] != "" {
			values = append(values, settings[s.Name])
		}
	}
	return values
}

// CapsCopy returns a copy of the driver's capabilities.
func (d *Driver) CapsCopy() acquisition.Caps {
	caps := acquisition.Caps{Modes: map[string][]string{}, Categories: slices.Clone(d.Caps.Categories), MaxPage: d.Caps.MaxPage}
	for mode, params := range d.Caps.Modes {
		caps.Modes[mode] = slices.Clone(params)
	}
	return caps
}

// AllowedHost reports whether credentials may be sent to target.
func AllowedHost(base *url.URL, hosts []string, target *url.URL) bool {
	if target == nil || (target.Scheme != "https" && target.Scheme != "http") || target.User != nil {
		return false
	}
	host := strings.ToLower(target.Hostname())
	if base != nil && host == strings.ToLower(base.Hostname()) && target.Scheme == base.Scheme {
		return true
	}
	return target.Scheme == "https" && slices.Contains(hosts, host)
}

// Error classes shared with the acquisition health model (§11.2).
const (
	ClassAuth        = "auth"
	ClassRateLimited = "rate_limited"
	ClassTransient   = "transient"
	ClassDefinition  = "definition"
)

// Fail returns a classified request error.
func Fail(class string) error { return &acquisition.RequestError{Class: class} }

// MaxResponseBytes bounds a native API response.
const MaxResponseBytes = 8 << 20

// Send runs req and classifies HTTP failures. It returns the body of a 2xx
// response.
func Send(ctx context.Context, doer Doer, req *http.Request) ([]byte, http.Header, error) {
	return send(ctx, doer, req, false)
}

func send(ctx context.Context, doer Doer, req *http.Request, payload bool) ([]byte, http.Header, error) {
	resp, err := doer.Do(req.WithContext(ctx))
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		var classified *acquisition.RequestError
		if errors.As(err, &classified) {
			return nil, nil, classified
		}
		return nil, nil, Fail(ClassTransient)
	}
	defer resp.Body.Close()
	switch {
	case acquisition.IsChallenge(resp):
		return nil, nil, Fail(ClassTransient)
	case payload && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone):
		return nil, nil, Fail("release_unavailable")
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, nil, Fail(ClassAuth)
	case resp.StatusCode == http.StatusTooManyRequests:
		now := time.Now()
		retry := RetryAfter(resp.Header.Get("Retry-After"), now)
		if !retry.After(now) {
			retry = now.Add(time.Hour)
		}
		return nil, nil, &acquisition.RequestError{Class: ClassRateLimited, RetryAt: retry}
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return nil, nil, Fail(ClassTransient)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return nil, nil, Fail(ClassTransient)
	}
	if len(body) > MaxResponseBytes {
		return nil, nil, Fail(ClassTransient)
	}
	return body, resp.Header, nil
}

// RetryAfter parses a Retry-After header; zero means unknown.
func RetryAfter(value string, now time.Time) time.Time {
	if seconds, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && seconds > 0 {
		return now.Add(time.Duration(seconds) * time.Second)
	}
	if at, err := http.ParseTime(value); err == nil {
		return at
	}
	return time.Time{}
}

// Criteria is a planner query in driver-neutral terms.
type Criteria struct {
	Mode    string // search, tv, movie
	Text    string
	IMDB    string // tt-prefixed, or empty
	TMDB    int
	TVDB    int
	Season  string
	Episode string
	Year    int
	// Categories are the standard Newznab ids requested.
	Categories []int
}

// Recent reports a query with no search terms, the RSS listing.
func (c Criteria) Recent() bool {
	return c.Text == "" && c.IMDB == "" && c.TMDB == 0 && c.TVDB == 0 && c.Season == "" && c.Episode == ""
}

// ParseCriteria reads the Newznab values the planner builds.
func ParseCriteria(values url.Values) Criteria {
	c := Criteria{Mode: values.Get("t"), Text: strings.TrimSpace(values.Get("q")),
		Season: strings.TrimSpace(values.Get("season")), Episode: strings.TrimSpace(values.Get("ep"))}
	switch c.Mode {
	case "tvsearch":
		c.Mode = "tv"
	case "movie", "search":
	default:
		c.Mode = "search"
	}
	if imdb := strings.TrimPrefix(strings.TrimSpace(values.Get("imdbid")), "tt"); imdb != "" {
		if n, err := strconv.Atoi(imdb); err == nil && n > 0 {
			c.IMDB = fmt.Sprintf("tt%07d", n)
		}
	}
	c.TMDB, _ = strconv.Atoi(values.Get("tmdbid"))
	c.TVDB, _ = strconv.Atoi(values.Get("tvdbid"))
	c.Year, _ = strconv.Atoi(values.Get("year"))
	for value := range strings.SplitSeq(values.Get("cat"), ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && n > 0 {
			c.Categories = append(c.Categories, n)
		}
	}
	return c
}

// Daily reports a Newznab daily-episode query (season=yyyy, ep=MM/dd) and
// returns the air date.
func (c Criteria) Daily() (time.Time, bool) {
	if len(c.Season) != 4 || !strings.Contains(c.Episode, "/") {
		return time.Time{}, false
	}
	at, err := time.Parse("2006 01/02", c.Season+" "+c.Episode)
	return at, err == nil
}

// Attributes builds Torznab-style release attributes, skipping empty values.
func Attributes(pairs ...string) map[string]string {
	result := map[string]string{}
	for i := 0; i+1 < len(pairs); i += 2 {
		if value := strings.TrimSpace(pairs[i+1]); value != "" {
			result[pairs[i]] = value
		}
	}
	return result
}

// SetFactors records freeleech and upload factors (ACQ-061).
func SetFactors(attributes map[string]string, download, upload float64) {
	attributes["downloadvolumefactor"] = strconv.FormatFloat(download, 'f', -1, 64)
	attributes["uploadvolumefactor"] = strconv.FormatFloat(upload, 'f', -1, 64)
}

// NewRelease starts a torrent release keyed by its GUID, as the other
// drivers key theirs.
func NewRelease(guid, title, download string) acquisition.Release {
	return acquisition.Release{Protocol: model.ProtocolTorrent, GUID: guid,
		Key: fmt.Sprintf("%x", sha256.Sum256([]byte(guid))), Title: title, Download: download}
}

// Tags records canonical tracker flags (ACQ-061) as a comma-separated
// attribute.
func Tags(attributes map[string]string, tags ...string) {
	if len(tags) > 0 {
		attributes["tags"] = strings.Join(tags, ",")
	}
}

// HTMLResponse recognizes HTML in place of a native API response. Individual
// drivers decide whether their API uses an HTML login response.
func HTMLResponse(body []byte) bool {
	page := bytes.TrimSpace(body)
	prefix := strings.ToLower(string(page[:min(len(page), len("<!doctype html"))]))
	return strings.HasPrefix(prefix, "<html") || prefix == "<!doctype html"
}

// Torrent checks the payload envelope and recognizes the HTML login response
// used by native tracker download endpoints.
func Torrent(body []byte) ([]byte, error) {
	if HTMLResponse(body) {
		return nil, Fail(ClassAuth)
	}
	if len(body) < 2 || body[0] != 'd' || body[len(body)-1] != 'e' {
		return nil, &acquisition.ErrPayloadInvalid{}
	}
	return body, nil
}

// Download fetches a payload URL, which must be on an allowed host.
func Download(ctx context.Context, doer Doer, base *url.URL, hosts []string, raw string, header http.Header) ([]byte, error) {
	target, err := url.Parse(raw)
	if err != nil || !AllowedHost(base, hosts, target) {
		return nil, Fail(ClassDefinition)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, Fail(ClassDefinition)
	}
	for name, values := range header {
		req.Header[name] = values
	}
	body, _, err := send(ctx, doer, req, true)
	if err != nil {
		return nil, err
	}
	return Torrent(body)
}

// ResolutionCategory maps a resolution to a standard Newznab subcategory of
// parent (2000 movies, 5000 TV).
func ResolutionCategory(parent int, resolution string) int {
	switch r := strings.ToLower(resolution); {
	case strings.Contains(r, "2160") || strings.Contains(r, "4k") || strings.Contains(r, "uhd"):
		return parent + 45
	case strings.Contains(r, "720") || strings.Contains(r, "1080"):
		return parent + 40
	case strings.Contains(r, "sd") || strings.Contains(r, "480") || strings.Contains(r, "576") || strings.Contains(r, "pal") || strings.Contains(r, "ntsc"):
		return parent + 30
	}
	return parent
}
