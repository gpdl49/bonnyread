// Package acquisition queries release providers. Release evaluation lives in
// internal/domain/evaluation.
package acquisition

import (
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/titlekey"

	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/egress"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const maxDocument = 8 << 20

type Movie struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	Year           int      `json:"year"`
	RuntimeMinutes *int     `json:"runtimeMinutes,omitempty"`
	ExternalIDs    []string `json:"externalIds,omitempty"`
}

type Client struct {
	base     *url.URL
	key      string
	http     *httpx.EgressClient
	metadata *httpx.EgressClient
}

func New(origin, key string) (*Client, error) {
	return NewWithEgress(origin, key, nil, nil)
}

func NewWithEgress(origin, key string, trackers, metadataProxy httpx.ProxyResolver) (*Client, error) {
	base, err := url.Parse(origin)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" || key == "" {
		return nil, errors.New("invalid fixture indexer origin or credential")
	}
	base.Path = "/" + strings.Trim(base.Path, "/")
	policy := httpx.Policy{Purpose: "indexer", Host: base.Hostname(), Class: httpx.AdminConfigured,
		Timeout: 10 * time.Second, MaxResponseBytes: maxDocument, DisableRetries: true,
		UserAgent: "Go-http-client/1.1"}
	indexer, err := egress.NewTrackerHTTPWithDefault(policy, trackers)
	if err != nil {
		return nil, err
	}
	policy.Purpose = "metadata"
	policy.EnvironmentProxy = true
	metadata, err := httpx.NewWithEgress(policy, metadataProxy)
	if err != nil {
		return nil, err
	}
	return &Client{base: base, key: key, http: indexer, metadata: metadata}, nil
}

// ErrNotConfigured means no fixture indexer is configured. A nil *Client
// returns it from every call, so a fresh install runs without one.
var ErrNotConfigured = errors.New("no indexer is configured (BONNYREAD_INDEXER_URL and BONNYREAD_INDEXER_KEY_FILE)")

func (client *Client) CloseIdleConnections() {
	if client == nil {
		return
	}
	client.http.CloseIdleConnections()
	client.metadata.CloseIdleConnections()
}

func (client *Client) Metadata(ctx context.Context, metadataID string) (Movie, error) {
	movie, err := client.CatalogMovie(ctx)
	if err != nil {
		return Movie{}, err
	}
	if movie.ID != metadataID {
		return Movie{}, ErrNotFound
	}
	return movie, nil
}

// CatalogMovie returns the single movie exposed by the configured fixture catalog.
func (client *Client) CatalogMovie(ctx context.Context) (Movie, error) {
	if client == nil {
		return Movie{}, ErrNotConfigured
	}
	data, err := client.get(ctx, client.metadata, client.base.JoinPath("metadata", "movie"), false)
	if err != nil {
		return Movie{}, err
	}
	var movie Movie
	if err := json.Unmarshal(data, &movie); err != nil || movie.ID == "" || movie.Title == "" || movie.Year < 1880 || movie.Year > 2100 {
		return Movie{}, errors.New("invalid fixture metadata")
	}
	if movie.RuntimeMinutes != nil && *movie.RuntimeMinutes <= 0 {
		movie.RuntimeMinutes = nil
	}
	redact := httpx.Redactor(client.key)
	movie.ID, movie.Title = redact(movie.ID), redact(movie.Title)
	for i, id := range movie.ExternalIDs {
		movie.ExternalIDs[i] = redact(id)
	}
	return movie, nil
}

var ErrNotFound = errors.New("fixture metadata ID not found")

// Search queries the fixture indexer. Evaluation against the movie slot's
// quality profile happens in the caller (04-evaluation). A release whose NZB
// link is outside the fixture endpoint has no Download URL.
func (client *Client) Search(ctx context.Context, movie Movie) ([]Release, error) {
	if client == nil {
		return nil, ErrNotConfigured
	}
	path := client.base.JoinPath("api")
	path.RawQuery = url.Values{"t": {"movie"}, "q": {titlekey.SearchText(movie.Title)}, "year": {strconv.Itoa(movie.Year)}, "apikey": {client.key}}.Encode()
	data, err := client.get(ctx, client.http, path, false)
	if err != nil {
		return nil, err
	}
	var feed struct {
		XMLName xml.Name `xml:"rss"`
		Items   []struct {
			ID         string `xml:"guid"`
			Title      string `xml:"title"`
			Link       string `xml:"link"`
			Attributes []struct {
				Name  string `xml:"name,attr"`
				Value string `xml:"value,attr"`
			} `xml:"attr"`
			Enclosure struct {
				URL string `xml:"url,attr"`
			} `xml:"enclosure"`
		} `xml:"channel>item"`
	}
	if err := xml.Unmarshal(data, &feed); err != nil {
		return nil, errors.New("invalid fixture RSS response")
	}
	releases := make([]Release, 0, len(feed.Items))
	ids := make(map[string]bool, len(feed.Items))
	redact := httpx.Redactor(client.key)
	for _, item := range feed.Items {
		if item.ID == "" || item.Title == "" || ids[item.ID] {
			return nil, errors.New("invalid fixture release identity")
		}
		ids[item.ID] = true
		link := item.Enclosure.URL
		if link == "" {
			link = item.Link
		}
		release := Release{Protocol: model.ProtocolUsenet, GUID: redact(item.ID), Key: redact(item.ID), Title: redact(item.Title)}
		for _, attr := range item.Attributes {
			if strings.EqualFold(attr.Name, "size") {
				if size, err := strconv.ParseInt(attr.Value, 10, 64); err == nil && size > 0 {
					release.Size = size
				}
				break
			}
		}
		if nzb, err := client.nzbURL(link); err == nil {
			q := nzb.Query()
			for name := range q {
				if strings.EqualFold(name, "apikey") {
					q.Del(name)
				}
			}
			nzb.RawQuery = q.Encode()
			if address := nzb.String(); redact(address) == address {
				release.Download = address
			}
		}
		releases = append(releases, release)
	}
	return releases, nil
}

func (client *Client) nzbURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil || !strings.EqualFold(parsed.Scheme, client.base.Scheme) ||
		!strings.EqualFold(parsed.Host, client.base.Host) || parsed.Fragment != "" ||
		path.Clean(parsed.Path) != parsed.Path ||
		!strings.HasPrefix(parsed.Path, client.base.JoinPath("get").Path+"/") {
		return nil, errors.New("NZB link is outside the fixture endpoint")
	}
	return parsed, nil
}

func (client *Client) Fetch(ctx context.Context, raw string) ([]byte, error) {
	if client == nil {
		return nil, ErrNotConfigured
	}
	path, err := client.nzbURL(raw)
	if err != nil {
		return nil, err
	}
	query := path.Query()
	query.Set("apikey", client.key)
	path.RawQuery = query.Encode()
	data, err := client.get(ctx, client.http, path, true)
	if err != nil {
		return nil, err
	}
	if err := validateNZB(data); err != nil {
		return nil, err
	}
	return data, nil
}

func validateNZB(data []byte) error {
	var nzb struct {
		XMLName xml.Name `xml:"nzb"`
		Files   []struct {
			Segments []string `xml:"segments>segment"`
		} `xml:"file"`
	}
	if err := xml.Unmarshal(data, &nzb); err != nil || len(nzb.Files) == 0 || nzb.XMLName.Space != "http://www.newzbin.com/DTD/2003/nzb" {
		return errors.New("fixture provider returned invalid NZB")
	}
	for _, file := range nzb.Files {
		if len(file.Segments) == 0 {
			return errors.New("fixture NZB has a file without segments")
		}
	}
	return nil
}

func (client *Client) get(ctx context.Context, outbound *httpx.EgressClient, path *url.URL, payload bool) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, path.String(), nil)
	if err != nil {
		return nil, errors.New("invalid fixture HTTP request")
	}
	response, err := outbound.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("fixture provider could not be reached")
	}
	defer response.Body.Close()
	if payload && (response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusGone) {
		return nil, &RequestError{Class: "release_unavailable"}
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fixture provider HTTP status %d", response.StatusCode)
	}
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, errors.New("could not read bounded fixture response")
	}
	return data, nil
}

// ProbeTarget uses the legacy indexer's tracker route.
func (client *Client) ProbeTarget(ctx context.Context) (httpx.ProbeTarget, bool) {
	if client == nil {
		return httpx.ProbeTarget{}, false
	}
	return client.http.ProbeTarget(ctx, client.base.String())
}
