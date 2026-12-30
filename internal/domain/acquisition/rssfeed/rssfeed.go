// Package rssfeed is the generic RSS indexer driver (03-acquisition §2.5,
// ACQ-021). It reads one torrent or Usenet RSS 2.0 or Atom feed, optionally
// with a session cookie (IPT/TL style), and answers only the recent listing:
// its capabilities have the single mode "recent", so search never queries it.
//
// Size, enclosure and magnet extraction follows the behaviour of autobrr
// internal/feed/rss.go (develop 95d8727): typed enclosures first, then the
// item link; sizes from the enclosure length (ignoring the placeholder
// lengths 1 and, for torrents, 39399), the description, and the size,
// contentLength and torrent extension elements, keeping the largest; and a
// freeleech marker from the title or description. The code is a fresh
// implementation.
package rssfeed

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html/charset"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Setting names of the rss driver. URL and Cookie are credentials.
const (
	SettingURL      = "url"
	SettingCookie   = "cookie"
	SettingProtocol = acquisition.RSSProtocolSetting
)

// MaxResponseBytes bounds a feed or payload response.
const MaxResponseBytes = 16 << 20

// Mode is the only capability mode: the recent listing.
const Mode = "recent"

// Doer sends one request through the indexer's tracker HTTP client.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Config configures a Client.
type Config struct {
	// Base is the indexer base URL. The feed and every download must be on
	// its host or a subdomain of it, so the cookie stays with that site.
	Base     *url.URL
	Settings map[string]string
	HTTP     Doer
}

// Client reads one feed.
type Client struct {
	base     *url.URL
	feed     *url.URL
	cookie   string
	protocol model.ReleaseProtocol
	http     Doer
	redact   func(string) string
}

// Validate checks the rss settings against the indexer base URL.
func Validate(base string, settings map[string]string) error {
	parsed, err := url.Parse(base)
	if err != nil || parsed.Hostname() == "" {
		return errors.New("enter the site's base URL")
	}
	_, err = feedURL(parsed, settings)
	return err
}

func feedURL(base *url.URL, settings map[string]string) (*url.URL, error) {
	for name := range settings {
		switch name {
		case SettingURL, SettingCookie, SettingProtocol:
		default:
			return nil, fmt.Errorf("unknown setting %q", name)
		}
	}
	switch settings[SettingProtocol] {
	case "", string(model.ProtocolTorrent), string(model.ProtocolUsenet):
	default:
		return nil, errors.New("protocol must be torrent or usenet")
	}
	if strings.ContainsAny(settings[SettingCookie], "\r\n") {
		return nil, errors.New("enter the cookie on one line")
	}
	raw := strings.TrimSpace(settings[SettingURL])
	if raw == "" {
		return nil, errors.New("enter the feed URL")
	}
	feed, err := url.Parse(raw)
	if err != nil || feed.Opaque != "" || feed.User != nil || feed.Fragment != "" ||
		(feed.Scheme != "http" && feed.Scheme != "https") || !allowedHost(base, feed) {
		return nil, errors.New("the feed URL must be an HTTP or HTTPS URL on the base URL's host or a subdomain of it")
	}
	return feed, nil
}

// allowedHost reports whether target is on base's host or a subdomain of it,
// with base's scheme.
func allowedHost(base, target *url.URL) bool {
	if target.Scheme != base.Scheme {
		return false
	}
	host, root := strings.ToLower(target.Hostname()), strings.ToLower(base.Hostname())
	if host == "" || root == "" {
		return false
	}
	if host == root {
		return target.Port() == base.Port()
	}
	return strings.HasSuffix(host, "."+root) && target.Port() == base.Port()
}

// Secrets lists the values to redact: the cookie and its values, and the
// feed URL's query values and long path segments, which carry passkeys.
func Secrets(settings map[string]string) []string {
	var secrets []string
	if cookie := strings.TrimSpace(settings[SettingCookie]); cookie != "" {
		secrets = append(secrets, cookie)
		for part := range strings.SplitSeq(cookie, ";") {
			if _, value, ok := strings.Cut(part, "="); ok && len(strings.TrimSpace(value)) >= 6 {
				secrets = append(secrets, strings.TrimSpace(value))
			}
		}
	}
	feed, err := url.Parse(strings.TrimSpace(settings[SettingURL]))
	if err != nil {
		return secrets
	}
	if feed.RawQuery != "" {
		secrets = append(secrets, feed.RawQuery)
	}
	split := func(r rune) bool { return strings.ContainsRune("/;&=", r) }
	for _, token := range strings.FieldsFunc(feed.RawQuery, split) {
		if len(token) >= 8 {
			secrets = append(secrets, token)
		}
	}
	for _, token := range strings.FieldsFunc(feed.Path, split) {
		if len(token) >= 16 {
			secrets = append(secrets, token)
		}
	}
	return secrets
}

// New returns a client for the configured feed.
func New(cfg Config) (*Client, error) {
	if cfg.Base == nil || cfg.HTTP == nil {
		return nil, errors.New("rss: base URL and HTTP client are required")
	}
	feed, err := feedURL(cfg.Base, cfg.Settings)
	if err != nil {
		return nil, err
	}
	return &Client{base: cfg.Base, feed: feed, cookie: strings.TrimSpace(cfg.Settings[SettingCookie]),
		protocol: acquisition.DriverProtocol(acquisition.RSS, cfg.Settings), http: cfg.HTTP,
		redact: httpx.Redactor(Secrets(cfg.Settings)...)}, nil
}

// Capabilities are fixed: the recent listing only, no categories.
func (c *Client) Capabilities() acquisition.Caps {
	return acquisition.Caps{Modes: map[string][]string{Mode: {}}, Categories: []acquisition.Category{}, MaxPage: 100}
}

// Recent reports whether values ask only for the recent listing
// (acquisition.RecentQuery), the one query a feed can answer.
func Recent(values url.Values) bool {
	for name, list := range values {
		switch name {
		case "cat":
		case "t":
			if len(list) != 1 || list[0] != "search" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// Query reads the feed. A feed has one page: any other offset, and any query
// other than the recent listing, returns an empty page without a request.
func (c *Client) Query(ctx context.Context, values url.Values, offset, _ int) (acquisition.Page, error) {
	if offset > 0 || !Recent(values) {
		return acquisition.Page{}, nil
	}
	data, err := c.get(ctx, c.feed, "application/rss+xml, application/atom+xml, application/xml;q=0.9, */*;q=0.1", false)
	if err != nil {
		return acquisition.Page{}, err
	}
	items, err := parse(data)
	if err != nil {
		return acquisition.Page{}, &acquisition.RequestError{Class: "definition"}
	}
	page := acquisition.Page{Count: len(items)}
	total := len(items)
	page.Total = &total
	for _, it := range items {
		if release, ok := c.release(it); ok {
			page.Releases = append(page.Releases, release)
		}
	}
	return page, nil
}

// Test reads the feed once.
func (c *Client) Test(ctx context.Context) error {
	_, err := c.Query(ctx, acquisition.RecentQuery(nil), 0, 1)
	return err
}

// Fetch downloads a torrent or NZB payload from the feed's site, with the
// cookie.
func (c *Client) Fetch(ctx context.Context, raw string, torrent bool) ([]byte, error) {
	if torrent != (c.protocol == model.ProtocolTorrent) {
		return nil, &acquisition.RequestError{Class: "definition"}
	}
	target, err := c.resolve(raw)
	if err != nil {
		return nil, &acquisition.RequestError{Class: "definition"}
	}
	accept := "application/x-nzb, */*;q=0.1"
	if torrent {
		accept = "application/x-bittorrent, */*;q=0.1"
	}
	data, err := c.get(ctx, target, accept, true)
	if err != nil {
		return nil, err
	}
	if torrent && (len(data) < 2 || data[0] != 'd' || data[len(data)-1] != 'e') {
		return nil, &acquisition.ErrPayloadInvalid{}
	}
	if !torrent && !acquisition.ValidNZB(data) {
		return nil, &acquisition.ErrPayloadInvalid{}
	}
	return data, nil
}

func (c *Client) resolve(raw string) (*url.URL, error) {
	ref, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || raw == "" {
		return nil, errors.New("invalid download URL")
	}
	target := c.feed.ResolveReference(ref)
	if target.User != nil || target.Opaque != "" || !allowedHost(c.base, target) {
		return nil, errors.New("download URL is outside the indexer's site")
	}
	target.Fragment = ""
	return target, nil
}

func (c *Client) get(ctx context.Context, target *url.URL, accept string, payload bool) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, &acquisition.RequestError{Class: "definition"}
	}
	req.Header.Set("Accept", accept)
	if c.cookie != "" {
		req.Header.Set("Cookie", c.cookie)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var limit *acquisition.RequestError
		if errors.As(err, &limit) {
			return nil, limit
		}
		return nil, &acquisition.RequestError{Class: "transient"}
	}
	defer resp.Body.Close()
	switch {
	case acquisition.IsChallenge(resp):
		return nil, &acquisition.RequestError{Class: "transient"}
	case payload && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone):
		return nil, &acquisition.RequestError{Class: "release_unavailable"}
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, &acquisition.RequestError{Class: "auth"}
	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, &acquisition.RequestError{Class: "rate_limited", RetryAt: retryAfter(resp.Header.Get("Retry-After"))}
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		// A redirect the client did not follow is usually a login page.
		return nil, &acquisition.RequestError{Class: "auth"}
	case resp.StatusCode != http.StatusOK:
		return nil, &acquisition.RequestError{Class: "transient"}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil || len(data) > MaxResponseBytes {
		return nil, &acquisition.RequestError{Class: "transient"}
	}
	return data, nil
}

func retryAfter(value string) time.Time {
	now := time.Now()
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 && seconds <= 86400*30 {
		return now.Add(time.Duration(seconds) * time.Second)
	}
	if date, err := http.ParseTime(value); err == nil && date.After(now) {
		return date
	}
	return now.Add(time.Hour)
}

// element is any feed element, kept for the extension heuristics.
type element struct {
	XMLName  xml.Name
	Attrs    []xml.Attr `xml:",any,attr"`
	Text     string     `xml:",chardata"`
	Children []element  `xml:",any"`
}

func (e element) attr(name string) string {
	for _, a := range e.Attrs {
		if strings.EqualFold(a.Name.Local, name) {
			return a.Value
		}
	}
	return ""
}

type enclosure struct {
	URL    string
	Length string
	Type   string
}

// item is one feed entry, from RSS 2.0 or Atom.
type item struct {
	GUID, Title, Description string
	Links                    []string
	Published                string
	Categories               []string
	Enclosures               []enclosure
	Extra                    []element
}

func parse(data []byte) ([]item, error) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	decoder.Strict = false
	decoder.Entity = xml.HTMLEntity
	decoder.CharsetReader = charset.NewReaderLabel
	var root element
	if err := decoder.Decode(&root); err != nil {
		return nil, err
	}
	var items []item
	switch strings.ToLower(root.XMLName.Local) {
	case "rss", "rdf":
		for _, child := range root.Children {
			switch strings.ToLower(child.XMLName.Local) {
			case "channel":
				for _, entry := range child.Children {
					if strings.EqualFold(entry.XMLName.Local, "item") {
						items = append(items, rssItem(entry))
					}
				}
			case "item": // RSS 1.0 puts items beside the channel.
				items = append(items, rssItem(child))
			}
		}
	case "feed":
		for _, entry := range root.Children {
			if strings.EqualFold(entry.XMLName.Local, "entry") {
				items = append(items, atomEntry(entry))
			}
		}
	default:
		return nil, errors.New("not an RSS or Atom feed")
	}
	return items, nil
}

func rssItem(e element) item {
	var it item
	for _, child := range e.Children {
		text := strings.TrimSpace(child.Text)
		atom := child.XMLName.Space == "http://www.w3.org/2005/Atom"
		switch name := strings.ToLower(child.XMLName.Local); {
		case name == "title" && !atom:
			it.Title = text
		case name == "guid" || (name == "id" && atom):
			it.GUID = text
		case name == "link" && !atom:
			it.Links = append(it.Links, text)
		case name == "pubdate" || name == "date" || (atom && (name == "published" || name == "updated")):
			if it.Published == "" {
				it.Published = text
			}
		case name == "description" || name == "encoded":
			if it.Description == "" || name == "description" {
				it.Description = child.Text
			}
		case name == "category" && !atom:
			it.Categories = append(it.Categories, text)
		case name == "enclosure":
			it.Enclosures = append(it.Enclosures, enclosure{URL: child.attr("url"), Length: child.attr("length"), Type: child.attr("type")})
		default:
			it.Extra = append(it.Extra, child)
		}
	}
	return it
}

func atomEntry(e element) item {
	var it item
	for _, child := range e.Children {
		text := strings.TrimSpace(child.Text)
		switch strings.ToLower(child.XMLName.Local) {
		case "title":
			it.Title = text
		case "id":
			it.GUID = text
		case "link":
			href := child.attr("href")
			switch strings.ToLower(child.attr("rel")) {
			case "enclosure":
				it.Enclosures = append(it.Enclosures, enclosure{URL: href, Length: child.attr("length"), Type: child.attr("type")})
			case "", "alternate":
				it.Links = append(it.Links, href)
			}
		case "published":
			it.Published = text
		case "updated":
			if it.Published == "" {
				it.Published = text
			}
		case "summary", "content":
			if it.Description == "" {
				it.Description = child.Text
			}
		case "category":
			it.Categories = append(it.Categories, cmp.Or(child.attr("term"), text))
		default:
			it.Extra = append(it.Extra, child)
		}
	}
	return it
}

var (
	sizePattern      = regexp.MustCompile(`(?i)([0-9]+(?:\.[0-9]+)?)\s*(b|kb|kib|kilobytes?|mb|mib|megabytes?|gb|gib|gigabytes?|tb|tib|terabytes?)\b`)
	freeleechPattern = regexp.MustCompile(`(?i)\bfreeleech\b`)
	htmlTagPattern   = regexp.MustCompile(`<[^>]*>`)
	magnetHref       = regexp.MustCompile(`(?i)href\s*=\s*["'](magnet:\?[^"']+)["']`)
)

func (c *Client) release(it item) (acquisition.Release, bool) {
	title := strings.TrimSpace(it.Title)
	if title == "" {
		return acquisition.Release{}, false
	}
	torrent := c.protocol == model.ProtocolTorrent
	link := ""
	for _, candidate := range it.Links {
		if candidate = strings.TrimSpace(candidate); candidate != "" {
			link = candidate
			break
		}
	}
	key := cmp.Or(it.GUID, link, title)
	r := acquisition.Release{Protocol: c.protocol, Key: fmt.Sprintf("%x", sha256.Sum256([]byte(key))),
		Title: c.redact(title), Attributes: map[string]string{}}
	if guid := it.GUID; guid != "" && c.redact(guid) == guid {
		if parsed, err := url.Parse(guid); err != nil || parsed.Host == "" {
			r.GUID = guid
		}
	}
	r.PublishedAt = parseDate(it.Published)

	var size int64
	grow := func(value int64) {
		if value > size {
			size = value
		}
	}
	var download, magnet string
	wanted, placeholder := "application/x-nzb", "1"
	if torrent {
		wanted = "application/x-bittorrent"
	}
	for _, e := range it.Enclosures {
		if !strings.EqualFold(strings.TrimSpace(e.Type), wanted) {
			continue
		}
		download = strings.TrimSpace(e.URL)
		if e.Length != placeholder && !(torrent && e.Length == "39399") {
			grow(parseSize(e.Length))
		}
		break
	}
	if download == "" {
		download = link
	}
	if qbittorrent.Magnet(download) {
		magnet, download = download, ""
	}
	if it.Description != "" {
		clean := htmlTagPattern.ReplaceAllString(it.Description, " ")
		for _, match := range sizePattern.FindAllString(clean, -1) {
			grow(parseSize(match))
		}
	}
	var seeders, peers, leechers int64 = -1, -1, -1
	var walk func([]element)
	walk = func(elements []element) {
		for _, e := range elements {
			text := strings.TrimSpace(e.Text)
			switch strings.ToLower(e.XMLName.Local) {
			case "size", "contentlengthhr":
				grow(parseSize(text))
			case "contentlength":
				if value, err := strconv.ParseInt(text, 10, 64); err == nil {
					grow(value)
				}
			case "infohash":
				if text != "" {
					r.Attributes["infohash"] = strings.ToLower(text)
				}
			case "magneturi":
				if qbittorrent.Magnet(text) {
					magnet = text
				}
			case "seeds", "seeders":
				seeders = parseCount(text, seeders)
			case "peers":
				peers = parseCount(text, peers)
			case "leechers":
				leechers = parseCount(text, leechers)
			case "language", "languages":
				r.Attributes["languages"] = strings.Trim(r.Attributes["languages"]+","+text, ",")
			case "torrent":
				walk(e.Children)
			case "attr": // newznab:attr and torznab:attr on Newznab-style RSS.
				value := e.attr("value")
				switch name := strings.ToLower(e.attr("name")); name {
				case "size":
					grow(parseSize(value))
				case "category":
					it.Categories = append(it.Categories, value)
				case "seeders":
					seeders = parseCount(value, seeders)
				case "peers":
					peers = parseCount(value, peers)
				case "leechers":
					leechers = parseCount(value, leechers)
				case "language", "languages":
					r.Attributes["languages"] = strings.Trim(r.Attributes["languages"]+","+value, ",")
				case "infohash":
					r.Attributes["infohash"] = strings.ToLower(value)
				case "magneturl":
					if qbittorrent.Magnet(value) {
						magnet = value
					}
				case "downloadvolumefactor", "uploadvolumefactor", "minimumratio", "minimumseedtime",
					"uploader", "announcetype", "releaseorigin", "trackertags",
					"imdb", "imdbid", "tmdbid", "tvdbid", "tvmazeid", "poster", "group", "usenetdate":
					r.Attributes[name] = value
				}
			}
		}
	}
	walk(it.Extra)
	if magnet == "" && torrent {
		if match := magnetHref.FindStringSubmatch(it.Description); match != nil {
			magnet = strings.ReplaceAll(match[1], "&amp;", "&")
		}
	}
	r.Size = size
	if seeders >= 0 {
		r.Attributes["seeders"] = strconv.FormatInt(seeders, 10)
	}
	if leechers >= 0 {
		r.Attributes["leechers"] = strconv.FormatInt(leechers, 10)
		if peers < 0 {
			peers = leechers + max(seeders, 0)
		}
	}
	if peers >= 0 {
		r.Attributes["peers"] = strconv.FormatInt(peers, 10)
	}
	if _, ok := r.Attributes["downloadvolumefactor"]; !ok &&
		(freeleechPattern.MatchString(title) || freeleechPattern.MatchString(it.Description)) {
		r.Attributes["downloadvolumefactor"] = "0"
	}
	for name, value := range r.Attributes {
		r.Attributes[name] = c.redact(value)
	}
	for _, category := range it.Categories {
		// Only Newznab numeric categories filter; tracker category names do not.
		if value, err := strconv.Atoi(strings.TrimSpace(category)); err == nil && value >= 1000 && value <= 99999 {
			r.Categories = append(r.Categories, value)
		} else if category != "" && r.Attributes["category"] == "" {
			r.Attributes["category"] = c.redact(category)
		}
	}
	switch {
	case download != "":
		if target, err := c.resolve(download); err == nil {
			r.Download = target.String()
		} else if torrent && magnet != "" {
			r.Download = magnet
		}
	case torrent && magnet != "":
		r.Download = magnet
	}
	return r, true
}

func parseCount(text string, fallback int64) int64 {
	if value, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64); err == nil && value >= 0 {
		return value
	}
	return fallback
}

// parseSize reads a byte count or a size such as "1.4 GiB" or "700 MB"
// (decimal units for kB, MB, GB, TB and binary units for KiB, MiB, GiB, TiB).
func parseSize(text string) int64 {
	text = strings.TrimSpace(text)
	if value, err := strconv.ParseInt(text, 10, 64); err == nil {
		return max(value, 0)
	}
	match := sizePattern.FindStringSubmatch(text)
	if match == nil {
		return 0
	}
	number, err := strconv.ParseFloat(match[1], 64)
	if err != nil || number < 0 {
		return 0
	}
	unit := strings.ToLower(match[2])
	multiplier := 1.0
	switch {
	case strings.HasPrefix(unit, "ki"):
		multiplier = 1 << 10
	case strings.HasPrefix(unit, "mi"):
		multiplier = 1 << 20
	case strings.HasPrefix(unit, "gi"):
		multiplier = 1 << 30
	case strings.HasPrefix(unit, "ti"):
		multiplier = 1 << 40
	case strings.HasPrefix(unit, "k"):
		multiplier = 1e3
	case strings.HasPrefix(unit, "m"):
		multiplier = 1e6
	case strings.HasPrefix(unit, "g"):
		multiplier = 1e9
	case strings.HasPrefix(unit, "t"):
		multiplier = 1e12
	}
	return int64(number * multiplier)
}

func parseDate(text string) time.Time {
	text = strings.TrimSpace(text)
	if text == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC1123Z, time.RFC1123, time.RFC3339, "Mon, 2 Jan 2006 15:04:05 -0700",
		"Mon, 2 Jan 2006 15:04:05 MST", "2006-01-02 15:04:05", time.RFC850, time.ANSIC} {
		if parsed, err := time.Parse(layout, text); err == nil {
			return parsed
		}
	}
	if parsed, err := http.ParseTime(text); err == nil {
		return parsed
	}
	return time.Time{}
}
