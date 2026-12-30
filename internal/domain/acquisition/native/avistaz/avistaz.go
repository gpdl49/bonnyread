// Package avistaz holds the Avistaz family native drivers (AvistaZ, CinemaZ,
// PrivateHD and AnimeZ): one torrent API behind a bearer token obtained with
// username, password and PID (03-acquisition ACQ-016, P1). Fixture-only: written from the
// sites' published API notes; no live account has validated it.
package avistaz

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native"
)

func family(id, name, host string, categories []acquisition.Category) native.Driver {
	return native.Driver{
		ID: id, Name: name, BaseURL: "https://" + host + "/",
		Hosts: []string{host},
		Settings: []native.Setting{
			{Name: "username", Label: "Username", Required: true},
			{Name: "password", Label: "Password", Secret: true, Required: true},
			{Name: "pid", Label: "PID", Secret: true, Required: true, Help: "The PID from your " + name + " profile."},
		},
		Caps: acquisition.Caps{
			Modes:      map[string][]string{"search": {"q"}, "movie": {"q", "imdbid", "tmdbid"}, "tv": {"q", "imdbid", "tvdbid", "season", "ep"}},
			Categories: categories,
			MaxPage:    100,
		},
		RequestDelay: 6 * time.Second,
		Assumptions: []string{
			"POST /api/v1/jackett/auth with form fields username, password and pid returns {token, expiry} (expiry in seconds)",
			"GET /api/v1/jackett/torrents?in=1&type=0|1|2&search=&imdb=&tmdb=&tvdb=&season=&episode= with Authorization: Bearer <token>",
			"type 1 is movies and 2 TV; type 0 searches both",
			"an expired token answers 401, after which one fresh login is tried",
			"the response is {data: [{id, url, download, file_name, file_size, info_hash, type (Movie|TV-Show|...), seed, leech, completed, created_at, video_quality, download_multiply, upload_multiply, movie_tv: {imdb, tmdb, tvdb}}]}",
			"created_at is 'yyyy-MM-dd HH:mm:ss' in UTC",
			"only the first page is read: the page size is not documented",
			"a 6 s request spacing, as other clients use for this family",
			"download is on the site host and is authorised by the URL alone",
		},
	}
}

var (
	videoCategories = []acquisition.Category{
		{ID: 2000, Name: "Movies", Children: []acquisition.Category{{ID: 2030, Name: "Movies/SD"}, {ID: 2040, Name: "Movies/HD"}, {ID: 2045, Name: "Movies/UHD"}}},
		{ID: 5000, Name: "TV", Children: []acquisition.Category{{ID: 5030, Name: "TV/SD"}, {ID: 5040, Name: "TV/HD"}, {ID: 5045, Name: "TV/UHD"}}},
	}
	movieCategories = videoCategories[:1]

	// AvistaZ is Asian film and TV.
	AvistaZ = family("avistaz", "AvistaZ", "avistaz.to", videoCategories)
	// CinemaZ is non-Asian, non-English film and TV.
	CinemaZ = family("cinemaz", "CinemaZ", "cinemaz.to", videoCategories)
	// PrivateHD is HD film and TV.
	PrivateHD = family("privatehd", "PrivateHD", "privatehd.to", videoCategories)
	// AnimeZ is anime.
	AnimeZ = family("animez", "AnimeZ", "animez.to", append([]acquisition.Category{{ID: 5070, Name: "TV/Anime"}}, movieCategories...))
)

func init() {
	for _, d := range []*native.Driver{&AvistaZ, &CinemaZ, &PrivateHD, &AnimeZ} {
		driver := d
		driver.New = func(config native.Config) (native.Tracker, error) { return newTracker(driver, config) }
	}
}

type tracker struct {
	driver  *native.Driver
	base    *url.URL
	form    url.Values
	http    native.Doer
	session native.SessionStore

	mu    sync.Mutex
	token string
}

func newTracker(driver *native.Driver, config native.Config) (native.Tracker, error) {
	if err := driver.Validate(config.Settings); err != nil {
		return nil, err
	}
	form := url.Values{"username": {config.Settings["username"]}, "password": {config.Settings["password"]}, "pid": {config.Settings["pid"]}}
	return &tracker{driver: driver, base: config.Base, form: form, http: config.HTTP, session: config.Session}, nil
}

// login returns a token: the cached or stored one unless fresh is set, else
// a new one, which is stored.
func (t *tracker) login(ctx context.Context, fresh bool) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !fresh && t.token != "" {
		return t.token, nil
	}
	if !fresh && t.session != nil {
		if stored, ok, err := t.session.Load(ctx); err != nil {
			return "", err
		} else if ok && stored.Token != "" && (stored.Expires.IsZero() || time.Now().Before(stored.Expires)) {
			t.token = stored.Token
			return t.token, nil
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.base.JoinPath("api", "v1", "jackett", "auth").String(), strings.NewReader(t.form.Encode()))
	if err != nil {
		return "", native.Fail(native.ClassDefinition)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	body, _, err := native.Send(ctx, t.http, req)
	if err != nil {
		return "", err
	}
	var result struct {
		Token  string `json:"token"`
		Expiry int64  `json:"expiry"`
	}
	if json.Unmarshal(body, &result) != nil {
		return "", native.Fail(native.ClassDefinition)
	}
	if result.Token == "" {
		// The site answers a rejected login with a message, not a token.
		return "", native.Fail(native.ClassAuth)
	}
	t.token = result.Token
	if t.session != nil {
		session := native.Session{Token: result.Token}
		if result.Expiry > 0 {
			// Renew a minute early so a request does not race expiry.
			session.Expires = time.Now().Add(time.Duration(result.Expiry)*time.Second - time.Minute)
		}
		if err := t.session.Save(ctx, session); err != nil {
			return "", err
		}
	}
	return t.token, nil
}

type response struct {
	Data []item `json:"data"`
}

type item struct {
	ID           int64    `json:"id"`
	URL          string   `json:"url"`
	Download     string   `json:"download"`
	FileName     string   `json:"file_name"`
	FileSize     int64    `json:"file_size"`
	InfoHash     string   `json:"info_hash"`
	Type         string   `json:"type"`
	Seed         int      `json:"seed"`
	Leech        int      `json:"leech"`
	Completed    int      `json:"completed"`
	CreatedAt    string   `json:"created_at"`
	VideoQuality string   `json:"video_quality"`
	DownMultiply *float64 `json:"download_multiply"`
	UpMultiply   *float64 `json:"upload_multiply"`
	MovieTV      struct {
		IMDB string `json:"imdb"`
		TMDB string `json:"tmdb"`
		TVDB string `json:"tvdb"`
	} `json:"movie_tv"`
}

// Params translates a planner query. It returns false for a query the API
// cannot answer.
func Params(c native.Criteria) (url.Values, bool) {
	params := url.Values{"in": {"1"}, "type": {"0"}}
	switch c.Mode {
	case "movie":
		params.Set("type", "1")
	case "tv":
		params.Set("type", "2")
	}
	if c.Text != "" {
		params.Set("search", c.Text)
	}
	if c.IMDB != "" {
		params.Set("imdb", c.IMDB)
	}
	if c.TMDB > 0 {
		params.Set("tmdb", strconv.Itoa(c.TMDB))
	}
	if c.TVDB > 0 {
		params.Set("tvdb", strconv.Itoa(c.TVDB))
	}
	if _, daily := c.Daily(); daily {
		return nil, false
	}
	if season, err := strconv.Atoi(c.Season); err == nil && season >= 0 {
		params.Set("season", strconv.Itoa(season))
		if episode, err := strconv.Atoi(c.Episode); err == nil && episode > 0 {
			params.Set("episode", strconv.Itoa(episode))
		}
	}
	return params, true
}

func (t *tracker) search(ctx context.Context, params url.Values) (response, error) {
	for attempt := range 2 {
		token, err := t.login(ctx, attempt > 0)
		if err != nil {
			return response{}, err
		}
		target := t.base.JoinPath("api", "v1", "jackett", "torrents")
		target.RawQuery = params.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
		if err != nil {
			return response{}, native.Fail(native.ClassDefinition)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		body, _, err := native.Send(ctx, t.http, req)
		if requestErr, ok := err.(*acquisition.RequestError); ok && requestErr.Class == native.ClassAuth && attempt == 0 {
			continue
		}
		if err != nil {
			return response{}, err
		}
		var result response
		if err := json.Unmarshal(body, &result); err != nil {
			return response{}, native.Fail(native.ClassDefinition)
		}
		return result, nil
	}
	return response{}, native.Fail(native.ClassAuth)
}

func (t *tracker) Query(ctx context.Context, values url.Values, offset, limit int) (acquisition.Page, error) {
	params, ok := Params(native.ParseCriteria(values))
	if !ok || offset > 0 {
		return acquisition.Page{}, nil
	}
	result, err := t.search(ctx, params)
	if err != nil {
		return acquisition.Page{}, err
	}
	page := acquisition.Page{Count: len(result.Data)}
	for _, entry := range result.Data {
		if release, ok := t.release(entry); ok {
			page.Releases = append(page.Releases, release)
		}
	}
	if limit > 0 && len(page.Releases) > limit {
		page.Releases = page.Releases[:limit]
	}
	return page, nil
}

func (t *tracker) release(entry item) (acquisition.Release, bool) {
	details, err := url.Parse(entry.URL)
	if err != nil || entry.ID <= 0 || strings.TrimSpace(entry.FileName) == "" || entry.Download == "" ||
		!native.AllowedHost(t.base, t.driver.Hosts, details) {
		return acquisition.Release{}, false
	}
	r := native.NewRelease(details.String(), entry.FileName, entry.Download)
	r.Size = entry.FileSize
	if at, err := time.Parse(time.DateTime, entry.CreatedAt); err == nil {
		r.PublishedAt = at.UTC()
	}
	parent := 0
	switch strings.ToLower(entry.Type) {
	case "movie":
		parent = 2000
	case "tv-show", "tv":
		parent = 5000
		if t.driver.ID == "animez" {
			r.Categories = []int{5000, 5070}
		}
	default:
		return acquisition.Release{}, false
	}
	if r.Categories == nil {
		r.Categories = []int{parent}
		if sub := native.ResolutionCategory(parent, entry.VideoQuality); sub != parent {
			r.Categories = append(r.Categories, sub)
		}
	}
	imdb := ""
	if n, err := strconv.Atoi(strings.TrimPrefix(entry.MovieTV.IMDB, "tt")); err == nil && n > 0 {
		imdb = strconv.Itoa(n)
	}
	r.Attributes = native.Attributes("seeders", strconv.Itoa(entry.Seed), "peers", strconv.Itoa(entry.Seed+entry.Leech),
		"grabs", strconv.Itoa(entry.Completed), "infohash", strings.ToLower(entry.InfoHash), "imdbid", imdb,
		"tmdbid", positive(entry.MovieTV.TMDB), "tvdbid", positive(entry.MovieTV.TVDB))
	// A missing multiplier is normal, not freeleech.
	down, up := 1.0, 1.0
	if entry.DownMultiply != nil && *entry.DownMultiply >= 0 && *entry.DownMultiply <= 1 {
		down = *entry.DownMultiply
	}
	if entry.UpMultiply != nil && *entry.UpMultiply > 0 {
		up = *entry.UpMultiply
	}
	native.SetFactors(r.Attributes, down, up)
	return r, true
}

func positive(value string) string {
	if n, err := strconv.ParseInt(value, 10, 64); err == nil && n > 0 {
		return strconv.FormatInt(n, 10)
	}
	return ""
}

func (t *tracker) Fetch(ctx context.Context, download string) ([]byte, error) {
	return native.Download(ctx, t.http, t.base, t.driver.Hosts, download, nil)
}

func (t *tracker) Test(ctx context.Context) error {
	if _, err := t.login(ctx, true); err != nil {
		return err
	}
	_, err := t.search(ctx, url.Values{"in": {"1"}, "type": {"0"}})
	return err
}
