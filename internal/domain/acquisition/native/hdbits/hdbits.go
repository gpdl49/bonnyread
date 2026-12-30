// Package hdbits is the HDBits native driver: the JSON torrents API
// authenticated by username and passkey (03-acquisition ACQ-016, P1).
// Fixture-only: written from HDBits' published API documentation; no live
// account has validated it.
package hdbits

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

// Driver describes HDBits.
var Driver = native.Driver{
	ID: "hdbits", Name: "HDBits", BaseURL: "https://hdbits.org/",
	Hosts:      []string{"hdbits.org"},
	Supersedes: []string{"hdbits"},
	Settings: []native.Setting{
		{Name: "username", Label: "Username", Required: true},
		{Name: "passkey", Label: "Passkey", Secret: true, Required: true, Help: "The passkey from your HDBits profile."},
	},
	Caps: acquisition.Caps{
		Modes: map[string][]string{"search": {"q"}, "movie": {"q", "imdbid"}, "tv": {"q", "tvdbid", "season", "ep"}},
		Categories: []acquisition.Category{
			{ID: 2000, Name: "Movies"},
			{ID: 5000, Name: "TV", Children: []acquisition.Category{{ID: 5080, Name: "TV/Documentary"}}},
		},
		MaxPage: 100,
	},
	Assumptions: []string{
		"POST /api/torrents with a JSON body {username, passkey, search?, imdb: {id}, tvdb: {id, season?, episode?}, category?, limit, page}",
		"page is zero-based and limit is at most 100",
		"the response is {status, message?, data: [...]}; status 0 is success, 4 or 5 an authentication failure",
		"data items carry id, hash, name, size, utadded (Unix time), seeders, leechers, times_completed, freeleech (yes|no), type_category, type_medium, type_origin, type_exclusive, imdb.id, tvdb.id",
		"type_category: 1 Movie, 2 TV, 3 Documentary; type_medium: 1 Blu-ray, 3 Encode, 4 Capture, 5 Remux, 6 WEB-DL",
		"type_origin 1 is an internal release",
		"the API returns no resolution, so releases get only the parent category",
		"downloads are /download.php?id=..&passkey=..",
	},
}

// New is set here: newTracker refers back to Driver.
func init() { Driver.New = newTracker }

type tracker struct {
	base     *url.URL
	username string
	passkey  string
	http     native.Doer
}

func newTracker(config native.Config) (native.Tracker, error) {
	if err := Driver.Validate(config.Settings); err != nil {
		return nil, err
	}
	return &tracker{base: config.Base, username: config.Settings["username"], passkey: config.Settings["passkey"], http: config.HTTP}, nil
}

type response struct {
	Status  int     `json:"status"`
	Message string  `json:"message"`
	Data    []entry `json:"data"`
}

type entry struct {
	ID            int64  `json:"id"`
	Hash          string `json:"hash"`
	Name          string `json:"name"`
	Size          int64  `json:"size"`
	UTAdded       int64  `json:"utadded"`
	Seeders       int    `json:"seeders"`
	Leechers      int    `json:"leechers"`
	TimesComplete int    `json:"times_completed"`
	Freeleech     string `json:"freeleech"`
	TypeCategory  int    `json:"type_category"`
	TypeMedium    int    `json:"type_medium"`
	TypeOrigin    int    `json:"type_origin"`
	TypeExclusive int    `json:"type_exclusive"`
	IMDB          *struct {
		ID int `json:"id"`
	} `json:"imdb"`
	TVDB *struct {
		ID int `json:"id"`
	} `json:"tvdb"`
}

// Body translates a planner query into the API request body, without
// credentials. It returns false for a query HDBits cannot answer.
func Body(c native.Criteria) (map[string]any, bool) {
	body := map[string]any{}
	if c.Text != "" {
		body["search"] = c.Text
	}
	if c.IMDB != "" {
		id, _ := strconv.Atoi(strings.TrimPrefix(c.IMDB, "tt"))
		body["imdb"] = map[string]int{"id": id}
	}
	if c.TVDB > 0 {
		tvdb := map[string]int{"id": c.TVDB}
		if season, err := strconv.Atoi(c.Season); err == nil && season >= 0 {
			tvdb["season"] = season
			if episode, err := strconv.Atoi(c.Episode); err == nil && episode > 0 {
				tvdb["episode"] = episode
			}
		}
		body["tvdb"] = tvdb
	}
	if c.TMDB > 0 && len(body) == 0 {
		return nil, false
	}
	switch c.Mode {
	case "movie":
		body["category"] = []int{1}
	case "tv":
		body["category"] = []int{2}
	}
	return body, true
}

func (t *tracker) post(ctx context.Context, body map[string]any) (response, error) {
	body["username"], body["passkey"] = t.username, t.passkey
	data, err := json.Marshal(body)
	if err != nil {
		return response{}, native.Fail(native.ClassDefinition)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.base.JoinPath("api", "torrents").String(), bytes.NewReader(data))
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
	switch result.Status {
	case 0:
		return result, nil
	case 4, 5:
		return response{}, native.Fail(native.ClassAuth)
	case 6, 7:
		return response{}, native.Fail(native.ClassDefinition)
	}
	if strings.Contains(strings.ToLower(result.Message), "too many") {
		return response{}, &acquisition.RequestError{Class: native.ClassRateLimited, RetryAt: time.Now().Add(time.Hour)}
	}
	return response{}, native.Fail(native.ClassTransient)
}

func (t *tracker) Query(ctx context.Context, values url.Values, offset, limit int) (acquisition.Page, error) {
	body, ok := Body(native.ParseCriteria(values))
	if !ok {
		return acquisition.Page{}, nil
	}
	limit = min(max(limit, 1), 100)
	if offset%limit != 0 {
		// Pages are whole multiples of limit; the planner always asks for
		// those.
		return acquisition.Page{}, nil
	}
	body["limit"], body["page"] = limit, offset/limit
	result, err := t.post(ctx, body)
	if err != nil {
		return acquisition.Page{}, err
	}
	page := acquisition.Page{Count: len(result.Data)}
	for _, item := range result.Data {
		if release, ok := t.release(item); ok {
			page.Releases = append(page.Releases, release)
		}
	}
	return page, nil
}

func (t *tracker) release(item entry) (acquisition.Release, bool) {
	if item.ID <= 0 || strings.TrimSpace(item.Name) == "" {
		return acquisition.Release{}, false
	}
	site := strings.TrimRight(t.base.String(), "/")
	guid := fmt.Sprintf("%s/details.php?id=%d", site, item.ID)
	download := fmt.Sprintf("%s/download.php?id=%d&passkey=%s", site, item.ID, url.QueryEscape(t.passkey))
	r := native.NewRelease(guid, item.Name, download)
	r.Size = item.Size
	if item.UTAdded > 0 {
		r.PublishedAt = time.Unix(item.UTAdded, 0).UTC()
	}
	switch item.TypeCategory {
	case 1:
		r.Categories = []int{2000}
	case 2:
		r.Categories = []int{5000}
	case 3:
		r.Categories = []int{5000, 5080}
	default:
		return acquisition.Release{}, false
	}
	imdb, tvdb := "", ""
	if item.IMDB != nil && item.IMDB.ID > 0 {
		imdb = strconv.Itoa(item.IMDB.ID)
	}
	if item.TVDB != nil && item.TVDB.ID > 0 {
		tvdb = strconv.Itoa(item.TVDB.ID)
	}
	r.Attributes = native.Attributes("seeders", strconv.Itoa(item.Seeders), "peers", strconv.Itoa(item.Seeders+item.Leechers),
		"grabs", strconv.Itoa(item.TimesComplete), "infohash", strings.ToLower(item.Hash), "imdbid", imdb, "tvdbid", tvdb)
	down := 1.0
	if strings.EqualFold(item.Freeleech, "yes") {
		down = 0
	}
	native.SetFactors(r.Attributes, down, 1)
	var tags []string
	if item.TypeOrigin == 1 {
		tags = append(tags, "internal")
	}
	if item.TypeExclusive == 1 {
		tags = append(tags, "exclusive")
	}
	native.Tags(r.Attributes, tags...)
	return r, true
}

func (t *tracker) Fetch(ctx context.Context, download string) ([]byte, error) {
	return native.Download(ctx, t.http, t.base, Driver.Hosts, download, nil)
}

func (t *tracker) Test(ctx context.Context) error {
	_, err := t.post(ctx, map[string]any{"limit": 1})
	return err
}
