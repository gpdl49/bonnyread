// Package filelist is the FileList native driver: the JSON API authenticated
// by the username and passkey (03-acquisition ACQ-016, P1). Fixture-only:
// written from FileList's public API notes; no live account has validated it.
package filelist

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

const (
	site    = "https://filelist.io"
	maxPage = 100
)

// Driver describes FileList.
var Driver = native.Driver{
	ID: "filelist", Name: "FileList", BaseURL: "https://filelist.io/",
	Hosts: []string{"filelist.io"},
	Settings: []native.Setting{
		{Name: "username", Label: "Username", Required: true, Help: "Your FileList username."},
		{Name: "passkey", Label: "Passkey", Secret: true, Required: true, Help: "The passkey from your FileList profile."},
	},
	Caps: acquisition.Caps{
		Modes: map[string][]string{"search": {"q"}, "movie": {"q", "imdbid"}, "tv": {"q", "imdbid", "season", "ep"}},
		Categories: []acquisition.Category{
			{ID: 2000, Name: "Movies", Children: []acquisition.Category{
				{ID: 2030, Name: "Movies/SD"}, {ID: 2040, Name: "Movies/HD"}, {ID: 2045, Name: "Movies/UHD"},
				{ID: 2050, Name: "Movies/BluRay"}}},
			{ID: 5000, Name: "TV", Children: []acquisition.Category{
				{ID: 5030, Name: "TV/SD"}, {ID: 5040, Name: "TV/HD"}, {ID: 5045, Name: "TV/UHD"},
				{ID: 5070, Name: "TV/Anime"}}},
		},
		MaxPage: maxPage,
	},
	Assumptions: []string{
		"documented limit of 150 API calls per hour",
		"GET /api.php?username=..&passkey=..&action=search-torrents&type=imdb|name&query=.. with optional season and episode",
		"action=latest-torrents with limit=100 lists the newest uploads",
		"the response is a JSON array of torrents and only one page is available",
		"errors are {error} objects (a message containing 'limit' is the call limit) or HTTP 401/403/429",
		"category is returned by name; the numeric category filter is not sent",
		"upload_date is 'yyyy-MM-dd HH:mm:ss', read as UTC although FileList may use Romanian local time",
		"daily episodes have no filter: the air date is added to a name query and dropped from an IMDb query",
		"download_link is on filelist.io and carries the passkey",
	},
}

// New is set here: newTracker refers back to Driver.
func init() { Driver.New = newTracker }

type tracker struct {
	base              *url.URL
	username, passkey string
	http              native.Doer
}

func newTracker(config native.Config) (native.Tracker, error) {
	if err := Driver.Validate(config.Settings); err != nil {
		return nil, err
	}
	return &tracker{base: config.Base, username: config.Settings["username"], passkey: config.Settings["passkey"],
		http: config.HTTP}, nil
}

type torrent struct {
	ID             int    `json:"id"`
	Name           string `json:"name"`
	IMDB           string `json:"imdb"`
	Freeleech      int    `json:"freeleech"`
	DoubleUp       int    `json:"doubleup"`
	UploadDate     string `json:"upload_date"`
	DownloadLink   string `json:"download_link"`
	Size           int64  `json:"size"`
	Internal       int    `json:"internal"`
	Moderated      int    `json:"moderated"`
	Category       string `json:"category"`
	Seeders        int    `json:"seeders"`
	Leechers       int    `json:"leechers"`
	TimesCompleted int    `json:"times_completed"`
}

// Params translates a planner query into API parameters. It returns false for
// a query FileList cannot answer: a TVDB or TMDb id without text or IMDb id.
func Params(c native.Criteria) (url.Values, bool) {
	if c.Recent() {
		return url.Values{"action": {"latest-torrents"}, "limit": {strconv.Itoa(maxPage)}}, true
	}
	if c.IMDB == "" && c.Text == "" {
		return nil, false
	}
	params := url.Values{"action": {"search-torrents"}, "type": {"name"}, "query": {c.Text}}
	if c.IMDB != "" {
		params.Set("type", "imdb")
		params.Set("query", c.IMDB)
	}
	if at, ok := c.Daily(); ok {
		if c.IMDB == "" {
			params.Set("query", c.Text+" "+at.Format("2006.01.02"))
		}
		return params, true
	}
	if c.Season != "" {
		params.Set("season", c.Season)
	}
	if c.Episode != "" {
		params.Set("episode", c.Episode)
	}
	return params, true
}

func (t *tracker) call(ctx context.Context, params url.Values) ([]torrent, error) {
	target := t.base.JoinPath("api.php")
	query := url.Values{"username": {t.username}, "passkey": {t.passkey}}
	for name, values := range params {
		query[name] = values
	}
	target.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, native.Fail(native.ClassDefinition)
	}
	req.Header.Set("Accept", "application/json")
	body, _, err := native.Send(ctx, t.http, req)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(body)
	switch {
	case len(trimmed) > 0 && trimmed[0] == '[':
		var items []torrent
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, native.Fail(native.ClassDefinition)
		}
		return items, nil
	case len(trimmed) > 0 && trimmed[0] == '{':
		var failure struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(trimmed, &failure); err != nil {
			return nil, native.Fail(native.ClassDefinition)
		}
		return nil, classify(failure.Error)
	}
	if native.HTMLResponse(trimmed) {
		return nil, native.Fail(native.ClassAuth)
	}
	return nil, native.Fail(native.ClassDefinition)
}

func classify(message string) error {
	message = strings.ToLower(message)
	switch {
	case strings.Contains(message, "limit"):
		// The limit is hourly and the reset time is not reported.
		return &acquisition.RequestError{Class: native.ClassRateLimited, RetryAt: time.Now().Add(time.Hour)}
	case strings.Contains(message, "passkey") || strings.Contains(message, "username") || strings.Contains(message, "auth"):
		return native.Fail(native.ClassAuth)
	}
	return native.Fail(native.ClassTransient)
}

func (t *tracker) Query(ctx context.Context, values url.Values, offset, limit int) (acquisition.Page, error) {
	params, ok := Params(native.ParseCriteria(values))
	if !ok || offset > 0 {
		return acquisition.Page{}, nil
	}
	items, err := t.call(ctx, params)
	if err != nil {
		return acquisition.Page{}, err
	}
	page := acquisition.Page{Count: len(items)}
	for _, item := range items {
		if release, ok := t.release(item); ok {
			page.Releases = append(page.Releases, release)
		}
	}
	if limit > 0 && len(page.Releases) > limit {
		page.Releases = page.Releases[:limit]
	}
	return page, nil
}

var categories = map[string][]int{
	"Filme SD":         {2000, 2030},
	"Filme DVD":        {2000, 2030},
	"Filme HD":         {2000, 2040},
	"Filme HD-RO":      {2000, 2040},
	"Filme 4K":         {2000, 2045},
	"Filme 4K Blu-Ray": {2000, 2045},
	"Filme Blu-Ray":    {2000, 2050},
	"Seriale SD":       {5000, 5030},
	"Seriale HD":       {5000, 5040},
	"Seriale 4K":       {5000, 5045},
	"Anime":            {5000, 5070},
}

func (t *tracker) release(item torrent) (acquisition.Release, bool) {
	ids, known := categories[item.Category]
	if !known || item.ID <= 0 || strings.TrimSpace(item.Name) == "" || item.DownloadLink == "" {
		return acquisition.Release{}, false
	}
	r := native.NewRelease(fmt.Sprintf("%s/details.php?id=%d", site, item.ID), item.Name, item.DownloadLink)
	r.Size = item.Size
	if at, err := time.Parse(time.DateTime, item.UploadDate); err == nil {
		r.PublishedAt = at.UTC()
	}
	r.Categories = append([]int(nil), ids...)
	imdb := ""
	if n, err := strconv.Atoi(strings.TrimPrefix(item.IMDB, "tt")); err == nil && n > 0 {
		imdb = strconv.Itoa(n)
	}
	r.Attributes = native.Attributes("seeders", strconv.Itoa(item.Seeders),
		"peers", strconv.Itoa(item.Seeders+item.Leechers), "grabs", strconv.Itoa(item.TimesCompleted), "imdbid", imdb)
	down, up := 1.0, 1.0
	if item.Freeleech != 0 {
		down = 0
	}
	if item.DoubleUp != 0 {
		up = 2
	}
	native.SetFactors(r.Attributes, down, up)
	var tags []string
	if item.Internal != 0 {
		tags = append(tags, "internal")
	}
	if item.Moderated != 0 {
		tags = append(tags, "approved")
	}
	native.Tags(r.Attributes, tags...)
	return r, true
}

func (t *tracker) Fetch(ctx context.Context, download string) ([]byte, error) {
	return native.Download(ctx, t.http, t.base, Driver.Hosts, download, nil)
}

func (t *tracker) Test(ctx context.Context) error {
	_, err := t.call(ctx, url.Values{"action": {"latest-torrents"}, "limit": {"1"}})
	return err
}
