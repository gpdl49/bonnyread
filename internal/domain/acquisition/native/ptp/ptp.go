// Package ptp is the PassThePopcorn native driver: the JSON torrent search
// authenticated by ApiUser and ApiKey headers (03-acquisition ACQ-016, P1).
// Fixture-only: written from PTP's API notes and the field names autobrr's
// pkg/ptp uses (D5a); no live account has validated it.
package ptp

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

// Driver describes PassThePopcorn.
var Driver = native.Driver{
	ID: "passthepopcorn", Name: "PassThePopcorn", BaseURL: "https://passthepopcorn.me/",
	Hosts: []string{"passthepopcorn.me"},
	Settings: []native.Setting{
		{Name: "apiuser", Label: "API user", Secret: true, Required: true, Help: "The ApiUser value from your PTP security settings."},
		{Name: "apikey", Label: "API key", Secret: true, Required: true, Help: "The ApiKey value from your PTP security settings."},
	},
	Caps: acquisition.Caps{
		Modes: map[string][]string{"search": {"q"}, "movie": {"q", "imdbid"}},
		Categories: []acquisition.Category{{ID: 2000, Name: "Movies", Children: []acquisition.Category{
			{ID: 2030, Name: "Movies/SD"}, {ID: 2040, Name: "Movies/HD"}, {ID: 2045, Name: "Movies/UHD"}}}},
		// One page of movie groups can hold many torrents.
		MaxPage: 1000,
	},
	Assumptions: []string{
		"GET /torrents.php?json=noredirect&searchstr=... with ApiUser and ApiKey headers returns JSON",
		"an IMDb id (tt1234567) is accepted as searchstr; an empty searchstr lists the newest uploads",
		"the response is {TotalResults, Page, Movies[{GroupId, Title, Year, ImdbId, Torrents[...]}], AuthKey, PassKey}",
		"only the first page is read: PTP pages by movie group, not by torrent",
		"UploadTime is 'yyyy-MM-dd HH:mm:ss' in UTC",
		"FreeleechType values: Freeleech (0x down), Half Leech (0.5x down), Neutral Leech (0x down and up)",
		"rejected credentials answer 401/403 or a non-JSON login page",
		"downloads are /torrents.php?action=download&id=..&authkey=..&torrent_pass=.. with the response's AuthKey and PassKey",
	},
}

// New is set here: newTracker refers back to Driver.
func init() { Driver.New = newTracker }

type tracker struct {
	base   *url.URL
	header http.Header
	http   native.Doer
}

func newTracker(config native.Config) (native.Tracker, error) {
	if err := Driver.Validate(config.Settings); err != nil {
		return nil, err
	}
	header := http.Header{}
	header.Set("ApiUser", config.Settings["apiuser"])
	header.Set("ApiKey", config.Settings["apikey"])
	return &tracker{base: config.Base, header: header, http: config.HTTP}, nil
}

type response struct {
	TotalResults string  `json:"TotalResults"`
	Page         string  `json:"Page"`
	AuthKey      string  `json:"AuthKey"`
	PassKey      string  `json:"PassKey"`
	Movies       []movie `json:"Movies"`
}

type movie struct {
	GroupID  string    `json:"GroupId"`
	Title    string    `json:"Title"`
	Year     string    `json:"Year"`
	ImdbID   *string   `json:"ImdbId"`
	Torrents []torrent `json:"Torrents"`
}

type torrent struct {
	ID            string  `json:"Id"`
	Quality       string  `json:"Quality"`
	Source        string  `json:"Source"`
	Container     string  `json:"Container"`
	Codec         string  `json:"Codec"`
	Resolution    string  `json:"Resolution"`
	Size          string  `json:"Size"`
	Scene         bool    `json:"Scene"`
	UploadTime    string  `json:"UploadTime"`
	Snatched      string  `json:"Snatched"`
	Seeders       string  `json:"Seeders"`
	Leechers      string  `json:"Leechers"`
	ReleaseName   string  `json:"ReleaseName"`
	Checked       bool    `json:"Checked"`
	GoldenPopcorn bool    `json:"GoldenPopcorn"`
	FreeleechType *string `json:"FreeleechType"`
}

// SearchString translates a planner query. It returns false for a query PTP
// cannot answer.
func SearchString(c native.Criteria) (string, bool) {
	switch {
	case c.Mode == "tv":
		return "", false
	case c.IMDB != "":
		return c.IMDB, true
	case c.TMDB > 0 && c.Text == "":
		return "", false
	}
	return c.Text, true
}

func (t *tracker) search(ctx context.Context, values url.Values) (response, error) {
	target := t.base.JoinPath("torrents.php")
	query := url.Values{"json": {"noredirect"}}
	if search := values.Get("searchstr"); search != "" {
		query.Set("searchstr", search)
	}
	target.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return response{}, native.Fail(native.ClassDefinition)
	}
	for name, values := range t.header {
		req.Header[name] = values
	}
	req.Header.Set("Accept", "application/json")
	body, _, err := native.Send(ctx, t.http, req)
	if err != nil {
		return response{}, err
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		// PTP answers rejected credentials with its login page.
		return response{}, native.Fail(native.ClassAuth)
	}
	var result response
	if err := json.Unmarshal(trimmed, &result); err != nil {
		return response{}, native.Fail(native.ClassTransient)
	}
	return result, nil
}

func (t *tracker) Query(ctx context.Context, values url.Values, offset, limit int) (acquisition.Page, error) {
	search, ok := SearchString(native.ParseCriteria(values))
	if !ok || offset > 0 {
		return acquisition.Page{}, nil
	}
	result, err := t.search(ctx, url.Values{"searchstr": {search}})
	if err != nil {
		return acquisition.Page{}, err
	}
	var page acquisition.Page
	for _, m := range result.Movies {
		for _, item := range m.Torrents {
			if release, ok := t.release(result, m, item); ok {
				page.Releases = append(page.Releases, release)
			}
		}
	}
	page.Count = len(page.Releases)
	if limit > 0 && len(page.Releases) > limit {
		page.Releases = page.Releases[:limit]
	}
	return page, nil
}

func (t *tracker) release(result response, m movie, item torrent) (acquisition.Release, bool) {
	id, err := strconv.Atoi(item.ID)
	group, groupErr := strconv.Atoi(m.GroupID)
	if err != nil || id <= 0 || groupErr != nil || strings.TrimSpace(item.ReleaseName) == "" ||
		result.AuthKey == "" || result.PassKey == "" {
		return acquisition.Release{}, false
	}
	site := strings.TrimRight(t.base.String(), "/")
	guid := fmt.Sprintf("%s/torrents.php?id=%d&torrentid=%d", site, group, id)
	download := fmt.Sprintf("%s/torrents.php?action=download&id=%d&authkey=%s&torrent_pass=%s", site, id,
		url.QueryEscape(result.AuthKey), url.QueryEscape(result.PassKey))
	r := native.NewRelease(guid, item.ReleaseName, download)
	r.Size, _ = strconv.ParseInt(item.Size, 10, 64)
	if at, err := time.Parse(time.DateTime, item.UploadTime); err == nil {
		r.PublishedAt = at.UTC()
	}
	r.Categories = []int{2000}
	if sub := native.ResolutionCategory(2000, item.Resolution); sub != 2000 {
		r.Categories = append(r.Categories, sub)
	}
	seeders, _ := strconv.Atoi(item.Seeders)
	leechers, _ := strconv.Atoi(item.Leechers)
	imdb := ""
	if m.ImdbID != nil {
		if n, err := strconv.Atoi(strings.TrimPrefix(*m.ImdbID, "tt")); err == nil && n > 0 {
			imdb = strconv.Itoa(n)
		}
	}
	r.Attributes = native.Attributes("seeders", strconv.Itoa(seeders), "peers", strconv.Itoa(seeders+leechers),
		"grabs", item.Snatched, "imdbid", imdb)
	down, up := 1.0, 1.0
	if item.FreeleechType != nil {
		switch strings.ToLower(strings.TrimSpace(*item.FreeleechType)) {
		case "freeleech":
			down = 0
		case "half leech":
			down = 0.5
		case "neutral leech":
			down, up = 0, 0
		}
	}
	native.SetFactors(r.Attributes, down, up)
	var tags []string
	if item.GoldenPopcorn {
		tags = append(tags, "golden")
	}
	if item.Checked {
		tags = append(tags, "approved")
	}
	if item.Scene {
		tags = append(tags, "scene")
	}
	native.Tags(r.Attributes, tags...)
	return r, true
}

func (t *tracker) Fetch(ctx context.Context, download string) ([]byte, error) {
	return native.Download(ctx, t.http, t.base, Driver.Hosts, download, t.header)
}

func (t *tracker) Test(ctx context.Context) error {
	_, err := t.search(ctx, url.Values{})
	return err
}
