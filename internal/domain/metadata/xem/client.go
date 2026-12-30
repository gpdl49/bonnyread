// Package xem reads TheXEM episode mappings for the canonical TVDB order.
package xem

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

const defaultOrigin = "https://thexem.info"

var (
	// ErrNoMapping means TheXEM reported no scene links for the series.
	ErrNoMapping = errors.New("no TheXEM episode mapping")
	// ErrUnavailable means the request failed or TheXEM reported a service failure.
	ErrUnavailable = errors.New("TheXEM unavailable")
	// ErrInvalidResponse means the response could not be trusted as mapping data.
	ErrInvalidResponse = errors.New("invalid TheXEM response")
)

type Config struct {
	ResolveProxy httpx.ProxyResolver
	// Origin optionally overrides the HTTP(S) origin, without the /map prefix.
	Origin string
}

type Client struct {
	origin string
	http   *httpx.EgressClient
}

func New(config Config) (*Client, error) {
	origin, class := config.Origin, httpx.AdminConfigured
	if origin == "" {
		origin, class = defaultOrigin, httpx.Untrusted
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawPath != "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("TheXEM requires an HTTP(S) origin")
	}
	client, err := httpx.NewWithEgress(httpx.Policy{
		Purpose:        "xem",
		Host:           u.Hostname(),
		Class:          class,
		DisableRetries: true,
	}, config.ResolveProxy)
	if err != nil {
		return nil, err
	}
	return &Client{origin: u.Scheme + "://" + u.Host, http: client}, nil
}

func (c *Client) CloseIdleConnections() { c.http.CloseIdleConnections() }

// EpisodeMappings fetches the scene links for a positive TVDB series ID.
// An invalid response returns no partial mappings.
func (c *Client) EpisodeMappings(ctx context.Context, tvdbID int64) (Mappings, error) {
	if tvdbID <= 0 {
		return nil, errors.New("TheXEM requires a positive TVDB series ID")
	}
	query := url.Values{"id": {strconv.FormatInt(tvdbID, 10)}, "origin": {"tvdb"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.origin+"/map/all?"+query.Encode(), nil)
	if err != nil {
		return nil, errors.New("could not construct TheXEM request")
	}
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: HTTP %d", ErrUnavailable, res.StatusCode)
	}
	body, err := io.ReadAll(res.Body)
	if errors.Is(err, httpx.ErrResponseTooLarge) {
		return nil, fmt.Errorf("%w: %w", ErrInvalidResponse, err)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return decodeMappings(body)
}

func decodeMappings(body []byte) (Mappings, error) {
	var response struct {
		Result  string
		Message string
		Data    json.RawMessage
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("%w: expected a JSON envelope", ErrInvalidResponse)
	}
	switch strings.ToLower(response.Result) {
	case "failure":
		message := strings.ToLower(response.Message)
		if strings.Contains(message, "no single connection") || strings.Contains(message, "no show with the tvdb_id") {
			return nil, ErrNoMapping
		}
		return nil, ErrUnavailable
	case "success":
	default:
		return nil, fmt.Errorf("%w: unknown result", ErrInvalidResponse)
	}

	var rows []struct {
		TVDB  *wireNumbering
		Scene *wireNumbering
	}
	if err := json.Unmarshal(response.Data, &rows); err != nil || rows == nil {
		return nil, fmt.Errorf("%w: expected an array of episode mappings", ErrInvalidResponse)
	}
	mappings := make(Mappings, 0, len(rows))
	for i, row := range rows {
		canonical, ok := row.TVDB.numbering()
		if !ok || canonical.Episode == 0 {
			return nil, fmt.Errorf("%w: row %d has invalid TVDB numbering", ErrInvalidResponse, i+1)
		}
		// TheXEM can return TVDB episodes without a scene link.
		if row.Scene == nil {
			continue
		}
		scene, ok := row.Scene.numbering()
		if !ok {
			return nil, fmt.Errorf("%w: row %d has invalid scene numbering", ErrInvalidResponse, i+1)
		}
		mappings = append(mappings, Mapping{Canonical: canonical, Scene: scene})
	}
	if len(mappings) == 0 {
		return nil, ErrNoMapping
	}
	return mappings, nil
}

type wireNumbering struct {
	Season   json.Number
	Episode  json.Number
	Absolute json.Number
}

func (w *wireNumbering) numbering() (Numbering, bool) {
	if w == nil {
		return Numbering{}, false
	}
	season, seasonErr := strconv.Atoi(w.Season.String())
	episode, episodeErr := strconv.Atoi(w.Episode.String())
	if seasonErr != nil || episodeErr != nil || season < 0 || episode < 0 {
		return Numbering{}, false
	}
	var absolute int
	if w.Absolute != "" {
		var err error
		absolute, err = strconv.Atoi(w.Absolute.String())
		if err != nil || absolute < 0 {
			return Numbering{}, false
		}
	}
	if episode == 0 && (season != 0 || absolute == 0) {
		return Numbering{}, false
	}
	return Numbering{Season: season, Episode: episode, Absolute: absolute}, true
}
