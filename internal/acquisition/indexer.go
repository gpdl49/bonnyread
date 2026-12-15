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

	"github.com/gpdl49/bonnyread/internal/store/model"
)

const (
	Newznab = "newznab"
	Torznab = "torznab"

	TorrentClientUnavailable = "torrent_client_unavailable"
)

type Limits struct {
	QueryLimit         int    `json:"queryLimit"`
	GrabLimit          int    `json:"grabLimit"`
	QueryWindow        string `json:"queryWindow"`
	GrabWindow         string `json:"grabWindow"`
	MinIntervalSeconds int    `json:"minIntervalSeconds"`
}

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
}

type IndexerClient struct {
	base *url.URL
	key  string
	http *http.Client
}

func NewIndexer(baseURL, key string) (*IndexerClient, error) {
	base, err := url.Parse(baseURL)
	if err != nil || base.Opaque != "" || base.Hostname() == "" ||
		(base.Scheme != "http" && base.Scheme != "https") ||
		base.User != nil || base.Fragment != "" || base.RawQuery != "" || base.ForceQuery {
		return nil, errors.New("indexer base URL must be an HTTP or HTTPS URL without credentials, query or fragment")
	}
	return &IndexerClient{base: base, key: key, http: &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}, nil
}

func (c *IndexerClient) endpoint() *url.URL {
	if strings.HasSuffix(strings.TrimRight(c.base.Path, "/"), "/api") {
		endpoint := *c.base
		endpoint.Path = strings.TrimRight(endpoint.Path, "/")
		return &endpoint
	}
	return c.base.JoinPath("api")
}

func (c *IndexerClient) get(ctx context.Context, target *url.URL) ([]byte, error) {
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
		return nil, &RequestError{Class: "definition"}
	}
	req.Header.Set("User-Agent", "bonnyread (+https://github.com/gpdl49/bonnyread)")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &RequestError{Class: "transient"}
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, &RequestError{Class: "auth"}
	case http.StatusTooManyRequests:
		return nil, &RequestError{Class: "rate_limited", RetryAt: retryAfter(resp.Header.Get("Retry-After"))}
	case http.StatusOK:
	default:
		return nil, &RequestError{Class: "transient"}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxDocument+1))
	if err != nil || len(data) > maxDocument {
		return nil, &RequestError{Class: "transient"}
	}
	var envelope struct {
		XMLName     xml.Name
		Code        int    `xml:"code,attr"`
		Description string `xml:"description,attr"`
	}
	if xml.Unmarshal(data, &envelope) == nil && envelope.XMLName.Local == "error" {
		return nil, classifyNewznab(envelope.Code, envelope.Description)
	}
	return data, nil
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
	data, err := c.get(ctx, target)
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
	return c.redactCaps(result), nil
}

func (c *IndexerClient) redact(value string) string {
	if c.key == "" {
		return value
	}
	return strings.NewReplacer(c.key, "[redacted]", url.QueryEscape(c.key), "[redacted]", url.PathEscape(c.key), "[redacted]").Replace(value)
}

func (c *IndexerClient) redactCaps(caps Caps) Caps {
	for i := range caps.Categories {
		caps.Categories[i].Name = c.redact(caps.Categories[i].Name)
		for j := range caps.Categories[i].Children {
			caps.Categories[i].Children[j].Name = c.redact(caps.Categories[i].Children[j].Name)
		}
	}
	for mode, params := range caps.Modes {
		if c.key != "" && strings.Contains(mode, c.key) {
			delete(caps.Modes, mode)
			continue
		}
		caps.Modes[mode] = slices.DeleteFunc(params, func(value string) bool {
			return c.key != "" && strings.Contains(value, c.key)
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
	data, err := c.get(ctx, target)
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
		guid := c.redact(item.GUID)
		if parsed, err := url.Parse(item.GUID); err == nil && parsed.Host != "" {
			// GUIDs sometimes contain private download URLs. Retain only the digest.
			guid = ""
		}
		r := Release{GUID: guid, Key: fmt.Sprintf("%x", sha256.Sum256([]byte(item.GUID))),
			Title: c.redact(item.Title), Size: item.Enclosure.Length, Attributes: map[string]string{}}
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
				r.Attributes[attr.Name] = c.redact(attr.Value)
			}
		}
		if download, err := c.downloadURL(firstNonEmpty(item.Enclosure.URL, item.Link)); err == nil {
			query := download.Query()
			for key := range query {
				if strings.EqualFold(key, "apikey") {
					query.Del(key)
				}
			}
			download.RawQuery = query.Encode()
			if c.redact(download.String()) == download.String() {
				r.Download = download.String()
			}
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
	data, err := c.get(ctx, target)
	if err != nil {
		return nil, err
	}
	if err := validateNZB(data); err != nil {
		return nil, &RequestError{Class: "definition"}
	}
	return data, nil
}

func IndexerProtocol(driver string) model.ReleaseProtocol {
	if driver == Torznab {
		return model.ProtocolTorrent
	}
	return model.ProtocolUsenet
}

// MovieVerdict applies movie evaluation and the availability of a download
// client to both search results and redacted RSS records.
func MovieVerdict(id string, release Release, movie Movie, profile Profile) model.Release {
	accepted, reasons := evaluate(release.Title, movie, profile)
	verdict := model.Release{ID: id, Title: release.Title, Protocol: release.Protocol, Accepted: accepted, Reasons: reasons}
	if release.Protocol == model.ProtocolTorrent {
		RejectTorrent(&verdict)
	}
	return verdict
}

func RejectTorrent(verdict *model.Release) {
	verdict.Protocol = model.ProtocolTorrent
	verdict.Accepted = false
	verdict.NZBURL = ""
	if !slices.Contains(verdict.Reasons, TorrentClientUnavailable) {
		verdict.Reasons = append(verdict.Reasons, TorrentClientUnavailable)
	}
}

func SearchResult(id string, release Release, movie Movie, profile Profile) model.Release {
	result := MovieVerdict(id, release, movie, profile)
	if result.Protocol == model.ProtocolUsenet {
		result.NZBURL = release.Download
		if release.Download == "" {
			result.Accepted = false
			result.Reasons = append(result.Reasons, "untrusted_nzb_origin")
		}
	}
	return result
}
