package acquisition

import (
	"context"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/downloads/payload"
	"github.com/gpdl49/bonnyread/internal/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/store/model"
)

const (
	Newznab   = "newznab"
	Torznab   = "torznab"
	Cardigann = "cardigann"
	// Native is a native tracker driver (§2.3); every P1 native is a
	// torrent tracker.
	Native = "native"
	// RSS is the generic RSS feed driver (ACQ-021); its protocol comes from
	// the indexer's RSSProtocolSetting.
	RSS = "rss"
	// RSSProtocolSetting names the rss driver setting holding "torrent" or
	// "usenet"; torrent is the default.
	RSSProtocolSetting = "protocol"

	TorrentClientUnavailable = "torrent_client_unavailable"
)

type Limits struct {
	QueryLimit         int    `json:"queryLimit"`
	GrabLimit          int    `json:"grabLimit"`
	QueryWindow        string `json:"queryWindow"`
	GrabWindow         string `json:"grabWindow"`
	MinIntervalSeconds int    `json:"minIntervalSeconds"`
	// BacklogSharePercent caps the backlog class at this share of the query
	// budget left after the RSS and interactive reserves (ACQ-066). Zero
	// means DefaultBacklogSharePercent.
	BacklogSharePercent int `json:"backlogSharePercent,omitempty"`
}

// Indexer budget defaults (OPN-004). The interactive reserve is not sized
// for indexers by the spec; it takes the 25 % that MET-082 reserves for
// interactive use of strict metadata budgets, pending OPN-004 validation.
const (
	DefaultBacklogSharePercent       = 50
	DefaultInteractiveReservePercent = 25
)

type FacetState struct {
	State        string    `json:"state"`
	Class        string    `json:"class,omitempty"`
	Escalation   int       `json:"escalation,omitempty"`
	Until        time.Time `json:"until,omitzero"`
	LastSuccess  time.Time `json:"lastSuccess,omitzero"`
	FailingSince time.Time `json:"failingSince,omitzero"`
}

type Outcome struct {
	Outcome string    `json:"outcome"`
	Count   int       `json:"count"`
	Reason  string    `json:"reason,omitempty"`
	Class   string    `json:"errorClass,omitempty"`
	RetryAt time.Time `json:"retryAt,omitzero"`
}

type RequestError struct {
	Class   string
	RetryAt time.Time
}

func (e *RequestError) Error() string { return "indexer request: " + e.Class }

type Category struct {
	ID       int        `xml:"id,attr" json:"id"`
	Name     string     `xml:"name,attr" json:"name"`
	Children []Category `xml:"subcat" json:"children,omitempty"`
}

type Caps struct {
	Modes      map[string][]string `json:"modes"`
	Categories []Category          `json:"categories"`
	MaxPage    int                 `json:"maxPage"`
}

type Release struct {
	Protocol    model.ReleaseProtocol `json:"protocol,omitempty"`
	GUID        string                `json:"guid"`
	Key         string                `json:"key"`
	Title       string                `json:"title"`
	Size        int64                 `json:"size,omitempty"`
	PublishedAt time.Time             `json:"publishedAt,omitzero"`
	Categories  []int                 `json:"categories,omitempty"`
	Attributes  map[string]string     `json:"attributes,omitempty"`
	Priority    int                   `json:"priority"`
	Download    string                `json:"download,omitempty"`
	// LinkGroups is a DDL release's download (ACQ-153), resolved at grab time
	// by ResolveRelease. Links carry secret URLs, so the field is never
	// serialised. No P1 driver sets it.
	LinkGroups []payload.LinkGroup `json:"-"`
}

type IndexerClient struct {
	base         *url.URL
	key          string
	http         *httpx.Client
	solver       *httpx.Solver
	beforeReplay func(context.Context) error
}

func NewIndexer(baseURL, key string) (*IndexerClient, error) {
	return NewIndexerWithEgress(baseURL, key, nil, nil, nil)
}

func NewIndexerWithEgress(baseURL, key string, proxy *httpx.Proxy, solver *httpx.Solver, beforeReplay func(context.Context) error) (*IndexerClient, error) {
	base, err := url.Parse(baseURL)
	if err != nil || base.Opaque != "" || base.Hostname() == "" ||
		(base.Scheme != "http" && base.Scheme != "https") ||
		base.User != nil || base.Fragment != "" || base.RawQuery != "" || base.ForceQuery {
		return nil, errors.New("indexer base URL must be an HTTP or HTTPS URL without credentials, query or fragment")
	}
	client, err := httpx.New(httpx.Policy{
		Purpose: "indexer", Host: base.Hostname(), Class: httpx.AdminConfigured,
		Timeout: 10 * time.Second, MaxResponseBytes: maxDocument, DisableRetries: true,
		Proxy: proxy, EnvironmentProxy: proxy == nil && solver == nil,
		UserAgent: "bonnyread (+https://github.com/gpdl49/bonnyread)",
	})
	if err != nil {
		return nil, err
	}
	return &IndexerClient{base: base, key: key, http: client, solver: solver, beforeReplay: beforeReplay}, nil
}

func (c *IndexerClient) CloseIdleConnections() {
	c.http.CloseIdleConnections()
	if c.solver != nil {
		c.solver.CloseIdleConnections()
	}
}

func (c *IndexerClient) endpoint() *url.URL {
	if strings.HasSuffix(strings.TrimRight(c.base.Path, "/"), "/api") {
		endpoint := *c.base
		endpoint.Path = strings.TrimRight(endpoint.Path, "/")
		return &endpoint
	}
	return c.base.JoinPath("api")
}

func (c *IndexerClient) get(ctx context.Context, target *url.URL) ([]byte, func(string) string, error) {
	query := target.Query()
	for name := range query {
		if strings.EqualFold(name, "apikey") {
			query.Del(name)
		}
	}
	if c.key != "" {
		query.Set("apikey", c.key)
	}
	target.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, nil, &RequestError{Class: "definition"}
	}
	var resp *http.Response
	var clearance string
	if c.solver == nil {
		resp, err = c.http.Do(req)
	} else {
		resp, clearance, err = c.solver.Do(c.http, req, isChallenge, c.beforeReplay)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		var limit *RequestError
		if errors.As(err, &limit) {
			return nil, nil, limit
		}
		return nil, nil, &RequestError{Class: "transient"}
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, nil, &RequestError{Class: "auth"}
	case http.StatusTooManyRequests:
		return nil, nil, &RequestError{Class: "rate_limited", RetryAt: retryAfter(resp.Header.Get("Retry-After"))}
	case http.StatusOK:
	default:
		return nil, nil, &RequestError{Class: "transient"}
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, &RequestError{Class: "transient"}
	}
	var envelope struct {
		XMLName     xml.Name
		Code        int    `xml:"code,attr"`
		Description string `xml:"description,attr"`
	}
	if xml.Unmarshal(data, &envelope) == nil && envelope.XMLName.Local == "error" {
		return nil, nil, classifyNewznab(envelope.Code, envelope.Description)
	}
	return data, httpx.Redactor(c.key, clearance), nil
}

// IsChallenge reports a Cloudflare or DDoS-Guard challenge page (ACQ-123).
func IsChallenge(resp *http.Response) bool { return isChallenge(resp) }

func isChallenge(resp *http.Response) bool {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusServiceUnavailable {
		return false
	}
	server := strings.ToLower(resp.Header.Get("Server"))
	if !strings.Contains(server, "cloudflare") && !strings.Contains(server, "ddos-guard") {
		return false
	}
	defer resp.Body.Close()
	page, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return false
	}
	_, markup, found := strings.Cut(strings.ToLower(string(page)), "<title")
	if !found {
		return false
	}
	_, markup, found = strings.Cut(markup, ">")
	title, _, closed := strings.Cut(markup, "</title>")
	return found && closed && (strings.Contains(title, "just a moment") ||
		strings.Contains(title, "attention required") || strings.Contains(title, "ddos-guard"))
}

func classifyNewznab(code int, description string) error {
	class := "transient"
	switch {
	case code == 100 || code == 101 || code == 102:
		class = "auth"
	case code == 500 || strings.Contains(strings.ToLower(description), "limit reached"):
		class = "rate_limited"
	}
	return &RequestError{Class: class}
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

func (c *IndexerClient) Capabilities(ctx context.Context) (Caps, error) {
	target := c.endpoint()
	target.RawQuery = "t=caps"
	data, redact, err := c.get(ctx, target)
	if err != nil {
		return Caps{}, err
	}
	var response struct {
		XMLName xml.Name `xml:"caps"`
		Limits  struct {
			Max int `xml:"max,attr"`
		} `xml:"limits"`
		Categories []Category `xml:"categories>category"`
		// An any field accepts new search modes without treating them as errors.
		Searching struct {
			Entries []struct {
				XMLName   xml.Name
				Available string `xml:"available,attr"`
				Params    string `xml:"supportedParams,attr"`
			} `xml:",any"`
		} `xml:"searching"`
	}
	if xml.Unmarshal(data, &response) != nil {
		return Caps{}, &RequestError{Class: "definition"}
	}
	result := Caps{Modes: map[string][]string{}, Categories: response.Categories, MaxPage: response.Limits.Max}
	if result.MaxPage <= 0 {
		result.MaxPage = 100
	}
	for _, mode := range response.Searching.Entries {
		if mode.Available != "yes" {
			continue
		}
		name := strings.TrimSuffix(mode.XMLName.Local, "-search")
		params := []string{}
		for parameter := range strings.SplitSeq(mode.Params, ",") {
			if parameter = strings.TrimSpace(parameter); parameter != "" && parameter != "rid" {
				params = append(params, parameter)
			}
		}
		if name == "search" && len(params) == 0 {
			params = []string{"q"}
		}
		result.Modes[name] = params
	}
	return redactCaps(result, redact), nil
}

func redactCaps(caps Caps, redact func(string) string) Caps {
	for i := range caps.Categories {
		caps.Categories[i].Name = redact(caps.Categories[i].Name)
		for j := range caps.Categories[i].Children {
			caps.Categories[i].Children[j].Name = redact(caps.Categories[i].Children[j].Name)
		}
	}
	for mode, params := range caps.Modes {
		if redact(mode) != mode {
			delete(caps.Modes, mode)
			continue
		}
		caps.Modes[mode] = slices.DeleteFunc(params, func(value string) bool {
			return redact(value) != value
		})
	}
	return caps
}

type Page struct {
	Releases []Release
	Count    int
	Total    *int
}

func (c *IndexerClient) Query(ctx context.Context, values url.Values, offset, limit int) (Page, error) {
	target := c.endpoint()
	query := url.Values{}
	for key, values := range values {
		query[key] = values
	}
	query.Set("offset", strconv.Itoa(offset))
	query.Set("limit", strconv.Itoa(limit))
	target.RawQuery = query.Encode()
	data, redact, err := c.get(ctx, target)
	if err != nil {
		return Page{}, err
	}
	var feed struct {
		XMLName  xml.Name `xml:"rss"`
		Response struct {
			Total *int `xml:"total,attr"`
		} `xml:"channel>response"`
		Items []struct {
			GUID      string `xml:"guid"`
			Title     string `xml:"title"`
			Link      string `xml:"link"`
			Published string `xml:"pubDate"`
			Enclosure struct {
				URL    string `xml:"url,attr"`
				Length int64  `xml:"length,attr"`
			} `xml:"enclosure"`
			Attrs []struct {
				Name  string `xml:"name,attr"`
				Value string `xml:"value,attr"`
			} `xml:"attr"`
		} `xml:"channel>item"`
	}
	if xml.Unmarshal(data, &feed) != nil {
		return Page{}, &RequestError{Class: "definition"}
	}
	page := Page{Count: len(feed.Items), Total: feed.Response.Total}
	for _, item := range feed.Items {
		if item.GUID == "" {
			continue
		}
		guid := redact(item.GUID)
		if parsed, err := url.Parse(item.GUID); err == nil && parsed.Host != "" {
			// GUIDs sometimes contain private download URLs. Retain only the digest.
			guid = ""
		}
		r := Release{GUID: guid, Key: fmt.Sprintf("%x", sha256.Sum256([]byte(item.GUID))),
			Title: redact(item.Title), Size: item.Enclosure.Length, Attributes: map[string]string{}}
		r.PublishedAt, _ = time.Parse(time.RFC1123Z, item.Published)
		if r.PublishedAt.IsZero() {
			r.PublishedAt, _ = http.ParseTime(item.Published)
		}
		for _, attr := range item.Attrs {
			switch attr.Name {
			case "category":
				if category, err := strconv.Atoi(attr.Value); err == nil && category > 0 {
					r.Categories = append(r.Categories, category)
				}
			case "size":
				if size, err := strconv.ParseInt(attr.Value, 10, 64); err == nil && size > 0 {
					r.Size = size
				}
			case "seeders", "peers", "infohash", "downloadvolumefactor", "uploadvolumefactor",
				"minimumratio", "minimumseedtime", "imdb", "imdbid", "tmdbid", "tvdbid",
				"tvmazeid", "poster", "group", "usenetdate", "magneturl":
				r.Attributes[attr.Name] = redact(attr.Value)
			}
		}
		link := firstNonEmpty(item.Enclosure.URL, item.Link)
		if qbittorrent.Magnet(link) && redact(link) == link {
			r.Download = link
		} else if download, err := c.downloadURL(link); err == nil {
			query := download.Query()
			for key := range query {
				if strings.EqualFold(key, "apikey") {
					query.Del(key)
				}
			}
			download.RawQuery = query.Encode()
			if redact(download.String()) == download.String() {
				r.Download = download.String()
			}
		}
		if r.Download == "" && qbittorrent.Magnet(r.Attributes["magneturl"]) && redact(r.Attributes["magneturl"]) == r.Attributes["magneturl"] {
			r.Download = r.Attributes["magneturl"]
		}
		page.Releases = append(page.Releases, r)
	}
	return page, nil
}

func firstNonEmpty(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func (c *IndexerClient) downloadURL(raw string) (*url.URL, error) {
	ref, err := url.Parse(raw)
	if err != nil || raw == "" {
		return nil, errors.New("invalid release download URL")
	}
	target := c.endpoint().ResolveReference(ref)
	if target.User != nil || target.Fragment != "" ||
		!strings.EqualFold(target.Host, c.base.Host) || target.Scheme != c.base.Scheme {
		return nil, errors.New("release download URL is outside the configured indexer origin")
	}
	return target, nil
}

func (c *IndexerClient) FetchNZB(ctx context.Context, raw string) ([]byte, error) {
	target, err := c.downloadURL(raw)
	if err != nil {
		return nil, &RequestError{Class: "definition"}
	}
	data, _, err := c.get(ctx, target)
	if err != nil {
		return nil, err
	}
	if err := validateNZB(data); err != nil {
		return nil, &RequestError{Class: "definition"}
	}
	return data, nil
}

func IndexerProtocol(driver string) model.ReleaseProtocol {
	return DriverProtocol(driver, nil)
}

// DriverProtocol is the protocol of an indexer's releases. Only the rss
// driver reads its settings (ACQ-021).
func DriverProtocol(driver string, settings map[string]string) model.ReleaseProtocol {
	if driver == RSS {
		if settings[RSSProtocolSetting] == string(model.ProtocolUsenet) {
			return model.ProtocolUsenet
		}
		return model.ProtocolTorrent
	}
	if driver == Torznab || driver == Cardigann || driver == Native {
		return model.ProtocolTorrent
	}
	return model.ProtocolUsenet
}

// ValidNZB reports whether data is an NZB document with segmented files.
func ValidNZB(data []byte) bool { return validateNZB(data) == nil }

func RejectTorrent(verdict *model.Release) {
	verdict.Protocol = model.ProtocolTorrent
	verdict.Accepted = false
	verdict.NZBURL = ""
	if !slices.Contains(verdict.Reasons, TorrentClientUnavailable) {
		verdict.Reasons = append(verdict.Reasons, TorrentClientUnavailable)
	}
}

// FetchTorrent retrieves a Torznab payload using the same origin, credentials,
// rate handling and outbound policy as the indexer's NZB path.
func (c *IndexerClient) FetchTorrent(ctx context.Context, raw string) ([]byte, error) {
	target, err := c.downloadURL(raw)
	if err != nil {
		return nil, &RequestError{Class: "definition"}
	}
	data, _, err := c.get(ctx, target)
	if err != nil {
		return nil, err
	}
	if len(data) < 2 || data[0] != 'd' || data[len(data)-1] != 'e' {
		return nil, &RequestError{Class: "definition"}
	}
	return data, nil
}
