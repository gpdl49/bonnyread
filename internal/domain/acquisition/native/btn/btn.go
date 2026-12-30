// Package btn is the BroadcasTheNet native driver: a JSON-RPC API keyed by
// the user's API key (03-acquisition ACQ-016, P1). Fixture-only: written from
// BTN's published API notes and the field names autobrr's pkg/btn uses (D5a);
// no live account has validated it.
package btn

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native"
)

const site = "https://broadcasthe.net"

// Driver describes BroadcasTheNet.
var Driver = native.Driver{
	ID: "broadcasthenet", Name: "BroadcasTheNet", BaseURL: "https://api.broadcasthe.net/",
	Hosts: []string{"api.broadcasthe.net", "broadcasthe.net"},
	Settings: []native.Setting{{Name: "apikey", Label: "API key", Secret: true, Required: true,
		Help: "The API key from your BTN security settings."}},
	Caps: acquisition.Caps{
		Modes: map[string][]string{"search": {"q"}, "tv": {"q", "season", "ep", "tvdbid"}},
		Categories: []acquisition.Category{{ID: 5000, Name: "TV", Children: []acquisition.Category{
			{ID: 5030, Name: "TV/SD"}, {ID: 5040, Name: "TV/HD"}, {ID: 5045, Name: "TV/UHD"}}}},
		MaxPage: 100,
	},
	// BTN documents 150 API calls an hour; spacing alone cannot enforce
	// that, so the indexer's hourly query limit must also be set.
	RequestDelay: 5 * time.Second,
	Assumptions: []string{
		"JSON-RPC 2.0 POST to https://api.broadcasthe.net/ with params [apikey, filters, limit, offset]",
		"getTorrents result is {results: string total, torrents: object keyed by torrent id}; an empty result may send torrents as []",
		"error code -32001 is an invalid API key and -32002 the hourly call limit",
		"filters Tvdb, Category (Episode|Season), Name (S01E02, Season 1 or yyyy.MM.dd) and Search (% wildcard)",
		"Time is a Unix timestamp string and Size a byte count string",
		"userInfo([apikey]) succeeds for a valid key and is used by Test",
		"DownloadURL is on broadcasthe.net and carries the user's authkey and passkey",
	},
}

// New is set here: newTracker refers back to Driver.
func init() { Driver.New = newTracker }

type tracker struct {
	endpoint *url.URL
	key      string
	http     native.Doer
	id       atomic.Int64
}

func newTracker(config native.Config) (native.Tracker, error) {
	if err := Driver.Validate(config.Settings); err != nil {
		return nil, err
	}
	return &tracker{endpoint: config.Base, key: config.Settings["apikey"], http: config.HTTP}, nil
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  []any  `json:"params"`
}

type rpcResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (t *tracker) call(ctx context.Context, method string, params []any, result any) error {
	body, err := json.Marshal(rpcRequest{JSONRPC: "2.0", ID: t.id.Add(1), Method: method, Params: params})
	if err != nil {
		return native.Fail(native.ClassDefinition)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return native.Fail(native.ClassDefinition)
	}
	req.Header.Set("Content-Type", "application/json-rpc")
	req.Header.Set("Accept", "application/json")
	data, _, err := native.Send(ctx, t.http, req)
	if err != nil {
		return err
	}
	var response rpcResponse
	if err := json.Unmarshal(data, &response); err != nil {
		return native.Fail(native.ClassDefinition)
	}
	if response.Error != nil {
		return classify(response.Error.Code, response.Error.Message)
	}
	if result != nil && json.Unmarshal(response.Result, result) != nil {
		return native.Fail(native.ClassDefinition)
	}
	return nil
}

func classify(code int, message string) error {
	switch {
	case code == -32001 || strings.Contains(strings.ToLower(message), "invalid api key"):
		return native.Fail(native.ClassAuth)
	case code == -32002 || strings.Contains(strings.ToLower(message), "call limit"):
		// BTN does not say when the hourly window resets.
		return &acquisition.RequestError{Class: native.ClassRateLimited, RetryAt: time.Now().Add(time.Hour)}
	}
	return native.Fail(native.ClassTransient)
}

type torrent struct {
	GroupName   string `json:"GroupName"`
	GroupID     string `json:"GroupID"`
	TorrentID   string `json:"TorrentID"`
	SeriesID    string `json:"SeriesID"`
	Series      string `json:"Series"`
	Category    string `json:"Category"`
	Snatched    string `json:"Snatched"`
	Seeders     string `json:"Seeders"`
	Leechers    string `json:"Leechers"`
	Source      string `json:"Source"`
	Container   string `json:"Container"`
	Codec       string `json:"Codec"`
	Resolution  string `json:"Resolution"`
	Origin      string `json:"Origin"`
	ReleaseName string `json:"ReleaseName"`
	Size        string `json:"Size"`
	Time        string `json:"Time"`
	TvdbID      string `json:"TvdbID"`
	TvrageID    string `json:"TvrageID"`
	ImdbID      string `json:"ImdbID"`
	InfoHash    string `json:"InfoHash"`
	DownloadURL string `json:"DownloadURL"`
}

type torrents struct {
	Results  string          `json:"results"`
	Torrents json.RawMessage `json:"torrents"`
}

// Filters translates a planner query into getTorrents filters. It returns
// false for a query BTN cannot answer.
func Filters(c native.Criteria) (map[string]any, bool) {
	filters := map[string]any{}
	if c.Mode == "movie" {
		return nil, false
	}
	if c.TVDB > 0 {
		filters["Tvdb"] = strconv.Itoa(c.TVDB)
	}
	if c.Text != "" {
		filters["Search"] = strings.Join(strings.Fields(c.Text), "%")
	}
	if at, ok := c.Daily(); ok {
		filters["Category"] = "Episode"
		filters["Name"] = at.Format("2006.01.02")
	} else if season, err := strconv.Atoi(c.Season); err == nil && season >= 0 {
		if episode, err := strconv.Atoi(c.Episode); err == nil && episode > 0 {
			filters["Category"] = "Episode"
			filters["Name"] = fmt.Sprintf("S%02dE%02d", season, episode)
		} else if c.Episode == "" {
			filters["Category"] = "Season"
			filters["Name"] = "Season " + strconv.Itoa(season)
		}
	}
	return filters, true
}

func (t *tracker) Query(ctx context.Context, values url.Values, offset, limit int) (acquisition.Page, error) {
	filters, ok := Filters(native.ParseCriteria(values))
	if !ok {
		return acquisition.Page{}, nil
	}
	limit = min(max(limit, 1), 1000)
	var result torrents
	if err := t.call(ctx, "getTorrents", []any{t.key, filters, limit, offset}, &result); err != nil {
		return acquisition.Page{}, err
	}
	items, err := decodeTorrents(result.Torrents)
	if err != nil {
		return acquisition.Page{}, err
	}
	page := acquisition.Page{Count: len(items)}
	if total, err := strconv.Atoi(result.Results); err == nil {
		page.Total = &total
	}
	for _, item := range items {
		if release, ok := t.release(item); ok {
			page.Releases = append(page.Releases, release)
		}
	}
	return page, nil
}

// decodeTorrents reads the torrents object, newest first. BTN may send an
// empty array instead of an empty object.
func decodeTorrents(raw json.RawMessage) ([]torrent, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) || bytes.Equal(raw, []byte("[]")) {
		return nil, nil
	}
	var byID map[string]torrent
	if err := json.Unmarshal(raw, &byID); err != nil {
		return nil, native.Fail(native.ClassDefinition)
	}
	items := make([]torrent, 0, len(byID))
	for _, item := range byID {
		items = append(items, item)
	}
	slices.SortFunc(items, func(a, b torrent) int {
		at, _ := strconv.ParseInt(a.Time, 10, 64)
		bt, _ := strconv.ParseInt(b.Time, 10, 64)
		if at != bt {
			return int(bt - at)
		}
		ai, _ := strconv.Atoi(a.TorrentID)
		bi, _ := strconv.Atoi(b.TorrentID)
		return bi - ai
	})
	return items, nil
}

func (t *tracker) release(item torrent) (acquisition.Release, bool) {
	id, err := strconv.Atoi(item.TorrentID)
	if err != nil || id <= 0 || strings.TrimSpace(item.ReleaseName) == "" || item.DownloadURL == "" {
		return acquisition.Release{}, false
	}
	guid := fmt.Sprintf("%s/torrents.php?id=%s&torrentid=%d", site, url.QueryEscape(item.GroupID), id)
	r := native.NewRelease(guid, item.ReleaseName, item.DownloadURL)
	r.Size, _ = strconv.ParseInt(item.Size, 10, 64)
	if unix, err := strconv.ParseInt(item.Time, 10, 64); err == nil && unix > 0 {
		r.PublishedAt = time.Unix(unix, 0).UTC()
	}
	r.Categories = []int{5000}
	if sub := native.ResolutionCategory(5000, item.Resolution); sub != 5000 {
		r.Categories = append(r.Categories, sub)
	}
	seeders, _ := strconv.Atoi(item.Seeders)
	leechers, _ := strconv.Atoi(item.Leechers)
	r.Attributes = native.Attributes("seeders", strconv.Itoa(seeders), "peers", strconv.Itoa(seeders+leechers),
		"grabs", item.Snatched, "infohash", strings.ToLower(item.InfoHash), "tvdbid", positive(item.TvdbID),
		"tvrageid", positive(item.TvrageID), "imdbid", positive(item.ImdbID))
	native.SetFactors(r.Attributes, 1, 1)
	switch strings.ToLower(item.Origin) {
	case "scene":
		native.Tags(r.Attributes, "scene")
	case "internal":
		native.Tags(r.Attributes, "internal")
	}
	return r, true
}

func positive(value string) string {
	if n, err := strconv.ParseInt(value, 10, 64); err == nil && n > 0 {
		return strconv.FormatInt(n, 10)
	}
	return ""
}

func (t *tracker) Fetch(ctx context.Context, download string) ([]byte, error) {
	return native.Download(ctx, t.http, t.endpoint, Driver.Hosts, download, nil)
}

func (t *tracker) Test(ctx context.Context) error {
	return t.call(ctx, "userInfo", []any{t.key}, nil)
}
