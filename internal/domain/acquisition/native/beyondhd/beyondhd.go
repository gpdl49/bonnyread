// Package beyondhd is the BeyondHD native driver: the torrents search API
// keyed by the user's API key and RSS key (03-acquisition ACQ-016, P1).
// Fixture-only: written from BeyondHD's published API notes; no live
// account has validated it.
package beyondhd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native"
)

// Driver describes BeyondHD.
var Driver = native.Driver{
	ID: "beyondhd", Name: "BeyondHD", BaseURL: "https://beyond-hd.me/",
	Hosts:      []string{"beyond-hd.me"},
	Supersedes: []string{"beyond-hd", "beyond-hd-oneurl"},
	Settings: []native.Setting{
		{Name: "apikey", Label: "API key", Secret: true, Required: true, Help: "The API key from your BeyondHD security settings."},
		{Name: "rsskey", Label: "RSS key", Secret: true, Required: true, Help: "The RSS key from your BeyondHD security settings."},
	},
	Caps: acquisition.Caps{
		Modes: map[string][]string{"search": {"q"}, "movie": {"q", "imdbid", "tmdbid"}, "tv": {"q", "imdbid", "season", "ep"}},
		Categories: []acquisition.Category{
			{ID: 2000, Name: "Movies", Children: []acquisition.Category{{ID: 2030, Name: "Movies/SD"}, {ID: 2040, Name: "Movies/HD"}, {ID: 2045, Name: "Movies/UHD"}}},
			{ID: 5000, Name: "TV", Children: []acquisition.Category{{ID: 5030, Name: "TV/SD"}, {ID: 5040, Name: "TV/HD"}, {ID: 5045, Name: "TV/UHD"}}},
		},
		MaxPage: 100,
	},
	Assumptions: []string{
		"POST /api/torrents/{apikey} with a JSON body {action: search, rsskey, search?, imdb_id?, tmdb_id?, categories?, page}",
		"the response is {status_code, status_message?, success, page, total_pages, total_results, results: [...]}; status_code 1 is success",
		"an invalid key answers 401/403 or status_code 0 with a message naming the key",
		"results carry id, name, info_hash, size, category (Movies|TV), type (UHD 100, 1080p, 720p, 480p, ...), seeders, leechers, times_completed, imdb_id (tt...), tmdb_id (movie/123 or tv/123), freeleech, promo25/50/75, internal, created_at (yyyy-MM-dd HH:mm:ss UTC), url, download_url",
		"only the first page is read: the page size is not documented",
		"season and episode are sent as search text (S01E02 or S01)",
		"download_url is on beyond-hd.me and carries the RSS key",
	},
}

// New is set here: newTracker refers back to Driver.
func init() { Driver.New = newTracker }

type tracker struct {
	base   *url.URL
	apiKey string
	rssKey string
	http   native.Doer
}

func newTracker(config native.Config) (native.Tracker, error) {
	if err := Driver.Validate(config.Settings); err != nil {
		return nil, err
	}
	return &tracker{base: config.Base, apiKey: config.Settings["apikey"], rssKey: config.Settings["rsskey"], http: config.HTTP}, nil
}

type response struct {
	StatusCode    int      `json:"status_code"`
	StatusMessage string   `json:"status_message"`
	TotalResults  int      `json:"total_results"`
	Results       []result `json:"results"`
}

type result struct {
	ID            int64   `json:"id"`
	Name          string  `json:"name"`
	InfoHash      string  `json:"info_hash"`
	Size          int64   `json:"size"`
	Category      string  `json:"category"`
	Type          string  `json:"type"`
	Seeders       int     `json:"seeders"`
	Leechers      int     `json:"leechers"`
	TimesComplete int     `json:"times_completed"`
	IMDB          string  `json:"imdb_id"`
	TMDB          string  `json:"tmdb_id"`
	Freeleech     int     `json:"freeleech"`
	Promo25       int     `json:"promo25"`
	Promo50       int     `json:"promo50"`
	Promo75       int     `json:"promo75"`
	Internal      int     `json:"internal"`
	CreatedAt     string  `json:"created_at"`
	URL           string  `json:"url"`
	DownloadURL   string  `json:"download_url"`
	Limited       float64 `json:"limited"`
}

// Body translates a planner query into the search body, without keys. It
// returns false for a query BeyondHD cannot answer.
func Body(c native.Criteria) (map[string]any, bool) {
	body := map[string]any{"action": "search"}
	text := c.Text
	if season, err := strconv.Atoi(c.Season); err == nil && season >= 0 && len(c.Season) < 4 {
		if episode, err := strconv.Atoi(c.Episode); err == nil && episode > 0 {
			text = strings.TrimSpace(fmt.Sprintf("%s S%02dE%02d", text, season, episode))
		} else {
			text = strings.TrimSpace(fmt.Sprintf("%s S%02d", text, season))
		}
	}
	if text != "" {
		body["search"] = text
	}
	if c.IMDB != "" {
		body["imdb_id"] = c.IMDB
	}
	if c.TMDB > 0 {
		body["tmdb_id"] = strconv.Itoa(c.TMDB)
	}
	if c.TVDB > 0 && c.IMDB == "" && c.Text == "" {
		return nil, false
	}
	switch c.Mode {
	case "movie":
		body["categories"] = "Movies"
	case "tv":
		body["categories"] = "TV"
	}
	return body, true
}

func (t *tracker) search(ctx context.Context, body map[string]any) (response, error) {
	body["rsskey"] = t.rssKey
	body["page"] = 1
	data, err := json.Marshal(body)
	if err != nil {
		return response{}, native.Fail(native.ClassDefinition)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.base.JoinPath("api", "torrents", t.apiKey).String(), bytes.NewReader(data))
	if err != nil {
		return response{}, native.Fail(native.ClassDefinition)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	raw, _, err := native.Send(ctx, t.http, req)
	if err != nil {
		return response{}, err
	}
	var result response
	if err := json.Unmarshal(raw, &result); err != nil {
		return response{}, native.Fail(native.ClassDefinition)
	}
	if result.StatusCode != 1 {
		message := strings.ToLower(result.StatusMessage)
		switch {
		case strings.Contains(message, "key") || strings.Contains(message, "unauthor"):
			return response{}, native.Fail(native.ClassAuth)
		case strings.Contains(message, "limit") || strings.Contains(message, "too many"):
			return response{}, &acquisition.RequestError{Class: native.ClassRateLimited}
		}
		return response{}, native.Fail(native.ClassTransient)
	}
	return result, nil
}

func (t *tracker) Query(ctx context.Context, values url.Values, offset, limit int) (acquisition.Page, error) {
	body, ok := Body(native.ParseCriteria(values))
	if !ok || offset > 0 {
		return acquisition.Page{}, nil
	}
	result, err := t.search(ctx, body)
	if err != nil {
		return acquisition.Page{}, err
	}
	page := acquisition.Page{Count: len(result.Results)}
	for _, item := range result.Results {
		if release, ok := t.release(item); ok {
			page.Releases = append(page.Releases, release)
		}
	}
	if limit > 0 && len(page.Releases) > limit {
		page.Releases = page.Releases[:limit]
	}
	return page, nil
}

func (t *tracker) release(item result) (acquisition.Release, bool) {
	if item.ID <= 0 || strings.TrimSpace(item.Name) == "" || item.DownloadURL == "" {
		return acquisition.Release{}, false
	}
	guid := fmt.Sprintf("%s/torrents/%d", strings.TrimRight(t.base.String(), "/"), item.ID)
	r := native.NewRelease(guid, item.Name, item.DownloadURL)
	r.Size = item.Size
	if at, err := time.Parse(time.DateTime, item.CreatedAt); err == nil {
		r.PublishedAt = at.UTC()
	}
	parent := 0
	switch strings.ToLower(item.Category) {
	case "movies":
		parent = 2000
	case "tv":
		parent = 5000
	default:
		return acquisition.Release{}, false
	}
	r.Categories = []int{parent}
	if sub := native.ResolutionCategory(parent, item.Type); sub != parent {
		r.Categories = append(r.Categories, sub)
	}
	imdb := ""
	if n, err := strconv.Atoi(strings.TrimPrefix(item.IMDB, "tt")); err == nil && n > 0 {
		imdb = strconv.Itoa(n)
	}
	tmdb := ""
	if _, id, ok := strings.Cut(item.TMDB, "/"); ok {
		if n, err := strconv.Atoi(id); err == nil && n > 0 {
			tmdb = strconv.Itoa(n)
		}
	}
	r.Attributes = native.Attributes("seeders", strconv.Itoa(item.Seeders), "peers", strconv.Itoa(item.Seeders+item.Leechers),
		"grabs", strconv.Itoa(item.TimesComplete), "infohash", strings.ToLower(item.InfoHash), "imdbid", imdb, "tmdbid", tmdb)
	down := 1.0
	switch {
	case item.Freeleech == 1 || item.Limited > 0:
		down = 0
	case item.Promo75 == 1:
		down = 0.25
	case item.Promo50 == 1:
		down = 0.5
	case item.Promo25 == 1:
		down = 0.75
	}
	native.SetFactors(r.Attributes, down, 1)
	if item.Internal == 1 {
		native.Tags(r.Attributes, "internal")
	}
	return r, true
}

func (t *tracker) Fetch(ctx context.Context, download string) ([]byte, error) {
	return native.Download(ctx, t.http, t.base, Driver.Hosts, download, nil)
}

func (t *tracker) Test(ctx context.Context) error {
	_, err := t.search(ctx, map[string]any{"action": "search"})
	return err
}
