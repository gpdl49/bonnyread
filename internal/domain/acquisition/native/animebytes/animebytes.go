// Package animebytes is the AnimeBytes native driver: the JSON scrape API
// authenticated by the username and passkey (03-acquisition ACQ-016, P1).
// Only the anime type is searched; music is out of scope. Fixture-only:
// written from AnimeBytes' public scrape API notes; no live account has
// validated it.
package animebytes

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native"
)

const (
	site    = "https://animebytes.tv"
	maxPage = 100
)

// Driver describes AnimeBytes.
var Driver = native.Driver{
	ID: "animebytes", Name: "AnimeBytes", BaseURL: "https://animebytes.tv/",
	Hosts: []string{"animebytes.tv"},
	Settings: []native.Setting{
		{Name: "username", Label: "Username", Required: true, Help: "Your AnimeBytes username."},
		{Name: "passkey", Label: "Passkey", Secret: true, Required: true, Help: "The passkey from your AnimeBytes profile."},
	},
	Caps: acquisition.Caps{
		Modes: map[string][]string{"search": {"q"}, "tv": {"q", "season", "ep"}, "movie": {"q"}},
		Categories: []acquisition.Category{
			{ID: 2000, Name: "Movies", Children: []acquisition.Category{
				{ID: 2030, Name: "Movies/SD"}, {ID: 2040, Name: "Movies/HD"}, {ID: 2045, Name: "Movies/UHD"}}},
			{ID: 5000, Name: "TV", Children: []acquisition.Category{{ID: 5070, Name: "TV/Anime"}}},
		},
		MaxPage: maxPage,
	},
	Assumptions: []string{
		"GET /scrape.php?torrent_pass=..&username=..&type=anime&searchstr=..&limit=N returns JSON",
		"an empty searchstr lists the newest uploads",
		"the response is {Matches, Limit, Results, Groups[{ID, CategoryName, FullName, GroupName, SeriesName, Year, Torrents[...]}]}",
		"limit counts groups, so only the first page is read and no total is reported",
		"season and episode are not sent: the API has no confirmed filter for them",
		"AnimeBytes has no release names: the title is '<SeriesName> <Year> [<Property>]'",
		"Property is a '|' separated list holding the resolution",
		"GroupName 'Movie' marks movies; every other group is anime TV",
		"RawDownMultiplier and RawUpMultiplier are the freeleech and upload factors",
		"UploadTime is 'yyyy-MM-dd HH:mm:ss' in UTC",
		"rejected credentials answer {error}, 401/403 or a non-JSON login page",
		"Link is a download URL on animebytes.tv that carries the passkey",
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

type response struct {
	Error  string  `json:"error"`
	Groups []group `json:"Groups"`
}

type group struct {
	GroupName  string          `json:"GroupName"`
	SeriesName string          `json:"SeriesName"`
	Year       json.RawMessage `json:"Year"` // a string or a number
	Torrents   []torrent       `json:"Torrents"`
}

type torrent struct {
	ID                int      `json:"ID"`
	RawDownMultiplier *float64 `json:"RawDownMultiplier"`
	RawUpMultiplier   *float64 `json:"RawUpMultiplier"`
	Link              string   `json:"Link"`
	Property          string   `json:"Property"`
	Snatched          int      `json:"Snatched"`
	Seeders           int      `json:"Seeders"`
	Leechers          int      `json:"Leechers"`
	Size              int64    `json:"Size"`
	UploadTime        string   `json:"UploadTime"`
}

// SearchString translates a planner query. It returns false for a query
// AnimeBytes cannot answer: one with identifiers but no text.
func SearchString(c native.Criteria) (string, bool) {
	if c.Text == "" && !c.Recent() {
		return "", false
	}
	return c.Text, true
}

func (t *tracker) search(ctx context.Context, search string, limit int) (response, error) {
	target := t.base.JoinPath("scrape.php")
	target.RawQuery = url.Values{
		"torrent_pass": {t.passkey}, "username": {t.username}, "type": {"anime"},
		"searchstr": {search}, "limit": {strconv.Itoa(limit)},
	}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return response{}, native.Fail(native.ClassDefinition)
	}
	req.Header.Set("Accept", "application/json")
	body, _, err := native.Send(ctx, t.http, req)
	if err != nil {
		return response{}, err
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return response{}, native.Fail(native.ClassAuth)
	}
	var result response
	if err := json.Unmarshal(trimmed, &result); err != nil {
		return response{}, native.Fail(native.ClassTransient)
	}
	if result.Error != "" {
		return response{}, classify(result.Error)
	}
	return result, nil
}

func classify(message string) error {
	message = strings.ToLower(message)
	if strings.Contains(message, "rate limit") || strings.Contains(message, "too many") {
		return &acquisition.RequestError{Class: native.ClassRateLimited, RetryAt: time.Now().Add(time.Hour)}
	}
	return native.Fail(native.ClassAuth)
}

func (t *tracker) Query(ctx context.Context, values url.Values, offset, limit int) (acquisition.Page, error) {
	search, ok := SearchString(native.ParseCriteria(values))
	if !ok || offset > 0 {
		return acquisition.Page{}, nil
	}
	if limit <= 0 || limit > maxPage {
		limit = maxPage
	}
	result, err := t.search(ctx, search, limit)
	if err != nil {
		return acquisition.Page{}, err
	}
	var page acquisition.Page
	for _, g := range result.Groups {
		for _, item := range g.Torrents {
			page.Count++
			if release, ok := t.release(g, item); ok {
				page.Releases = append(page.Releases, release)
			}
		}
	}
	if len(page.Releases) > limit {
		page.Releases = page.Releases[:limit]
	}
	return page, nil
}

var resolutionToken = regexp.MustCompile(`(?i)^(\d{3,4}[pi]|\d{3,4}x\d{3,4}|4k)$`)

func resolution(property string) string {
	for token := range strings.SplitSeq(property, "|") {
		if token = strings.TrimSpace(token); resolutionToken.MatchString(token) {
			return token
		}
	}
	return ""
}

func (t *tracker) release(g group, item torrent) (acquisition.Release, bool) {
	series, property := strings.TrimSpace(g.SeriesName), strings.TrimSpace(item.Property)
	if item.ID <= 0 || series == "" || property == "" || item.Link == "" {
		return acquisition.Release{}, false
	}
	title := series
	if year := strings.Trim(string(g.Year), `"`); year != "" && year != "null" && year != "0" {
		title += " " + year
	}
	title += " [" + property + "]"
	r := native.NewRelease(fmt.Sprintf("%s/torrent/%d/group", site, item.ID), title, item.Link)
	r.Size = item.Size
	if at, err := time.Parse(time.DateTime, item.UploadTime); err == nil {
		r.PublishedAt = at.UTC()
	}
	if strings.EqualFold(g.GroupName, "Movie") {
		r.Categories = []int{2000}
		if sub := native.ResolutionCategory(2000, resolution(property)); sub != 2000 {
			r.Categories = append(r.Categories, sub)
		}
	} else {
		r.Categories = []int{5000, 5070}
	}
	r.Attributes = native.Attributes("seeders", strconv.Itoa(item.Seeders),
		"peers", strconv.Itoa(item.Seeders+item.Leechers), "grabs", strconv.Itoa(item.Snatched))
	down, up := 1.0, 1.0
	if item.RawDownMultiplier != nil {
		down = *item.RawDownMultiplier
	}
	if item.RawUpMultiplier != nil {
		up = *item.RawUpMultiplier
	}
	native.SetFactors(r.Attributes, down, up)
	return r, true
}

func (t *tracker) Fetch(ctx context.Context, download string) ([]byte, error) {
	return native.Download(ctx, t.http, t.base, Driver.Hosts, download, nil)
}

func (t *tracker) Test(ctx context.Context) error {
	_, err := t.search(ctx, "", 1)
	return err
}
