//go:build wasip1

// Command example-subtitles is the reference first-party plug-in: a subtitle
// provider for a synthetic site. It shows the patterns real providers use:
// credentials from settings, http_do through the host, host-side HTML and
// regex parsing (hot loops stay out of the guest, D27) and kv caching. Its
// conformance kit replays recorded HTTP fixtures (PLT-153).
//
//	GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o plugin.wasm .
package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"github.com/gpdl49/bonnyread/sdk/guest"
)

const origin = "https://api.subtitles.example.test"

//go:embed manifest.json
var manifest json.RawMessage

type settings struct {
	APIKey string `json:"api_key"`
}

var current settings

func init() {
	guest.Register(guest.Plugin{
		Describe: func() (any, error) { return manifest, nil },
		Configure: func(raw json.RawMessage) (any, error) {
			var s settings
			if err := json.Unmarshal(raw, &s); err != nil {
				return nil, err
			}
			if s.APIKey == "" {
				return nil, errors.New("api_key is required")
			}
			current = s
			return map[string]bool{"ok": true}, nil
		},
	})
}

func main() {}

type searchRequest struct {
	Title    string `json:"title"`
	Year     int    `json:"year,omitempty"`
	Language string `json:"language"`
}

type subtitle struct {
	ID        string `json:"id"`
	Release   string `json:"release"`
	Group     string `json:"group,omitempty"`
	Language  string `json:"language"`
	HI        bool   `json:"hearing_impaired"`
	Downloads int    `json:"downloads"`
}

type searchResponse struct {
	Results []subtitle `json:"results"`
}

//go:wasmexport bonny_search
func search(ptr, length uint32) uint64 { return guest.Handle(ptr, length, doSearch) }

//go:wasmexport bonny_test
func test(ptr, length uint32) uint64 { return guest.Handle(ptr, length, doTest) }

func get(path string, query url.Values) (*guest.HTTPResponse, error) {
	target := origin + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	resp, err := guest.HTTPDo(guest.HTTPRequest{URL: target, Headers: map[string][]string{
		"X-Api-Key": {current.APIKey}, "Accept": {"text/html"},
	}})
	if err != nil {
		return nil, err
	}
	switch {
	case resp.Status == 401 || resp.Status == 403:
		return nil, errors.New("upstream_auth_failed")
	case resp.Status == 429:
		return nil, errors.New("rate_limited")
	case resp.Status != 200:
		return nil, errors.New("upstream status " + itoa(resp.Status))
	}
	return resp, nil
}

func doSearch(req searchRequest) (searchResponse, error) {
	if strings.TrimSpace(req.Title) == "" || req.Language == "" {
		return searchResponse{}, errors.New("title and language are required")
	}
	query := url.Values{"q": {req.Title}, "lang": {req.Language}}
	if req.Year != 0 {
		query.Set("year", itoa(req.Year))
	}
	cacheKey := "search:" + query.Encode()
	if cached, ok, err := guest.KVGet(cacheKey); err == nil && ok {
		var out searchResponse
		if json.Unmarshal(cached, &out) == nil {
			return out, nil
		}
	}
	resp, err := get("/search", query)
	if err != nil {
		return searchResponse{}, err
	}
	rows, err := guest.HTMLSelect(string(resp.Body), "table.results tr.subtitle")
	if err != nil {
		return searchResponse{}, err
	}
	out := searchResponse{Results: []subtitle{}}
	for _, row := range rows {
		s := subtitle{ID: row.Attrs["data-id"], Language: row.Attrs["data-lang"], HI: row.Attrs["data-hi"] == "1"}
		// HTML is the row's inner HTML; table cells parse only inside a table.
		cells, err := guest.HTMLSelect("<table><tr>"+row.HTML+"</tr></table>", "td")
		if err != nil || len(cells) < 2 {
			continue
		}
		s.Release = strings.TrimSpace(cells[0].Text)
		s.Downloads = atoi(strings.TrimSpace(cells[1].Text))
		// The release group is the suffix after the last hyphen (.NET regex,
		// matched host-side).
		if m, err := guest.RegexFind(`-(?<group>[A-Za-z0-9]+)$`, s.Release, guest.RegexOptions{}); err == nil && len(m) > 0 {
			for _, g := range m[0].Groups {
				if g.Name == "group" {
					s.Group = g.Value
				}
			}
		}
		out.Results = append(out.Results, s)
	}
	if data, err := json.Marshal(out); err == nil {
		_ = guest.KVPut(cacheKey, data, 0)
	}
	return out, nil
}

func doTest(struct{}) (map[string]bool, error) {
	if _, err := get("/ping", nil); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return n
		}
		n = n*10 + int(c-'0')
	}
	return n
}
