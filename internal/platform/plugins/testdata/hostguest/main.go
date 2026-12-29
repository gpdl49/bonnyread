//go:build wasip1

// This WASI reactor calls each host function through the guest SDK with
// synthetic inputs, for the host's tests.
package main

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/sdk/guest"
)

var (
	calls      int
	configured json.RawMessage
)

func init() {
	guest.Register(guest.Plugin{
		Describe: func() (any, error) { return map[string]int{"abi": guest.ABIVersion}, nil },
		Configure: func(cfg json.RawMessage) (any, error) {
			configured = cfg
			return map[string]bool{"ok": true}, nil
		},
	})
}

func main() {}

type request struct {
	Op     string            `json:"op"`
	URL    string            `json:"url"`
	Solver bool              `json:"solver"`
	Key    string            `json:"key"`
	Value  string            `json:"value"`
	Size   int               `json:"size"`
	Args   map[string]string `json:"args"`
	Data   []byte            `json:"data"`
}

//go:wasmexport bonny_host
func host(ptr, length uint32) uint64 { return guest.Handle(ptr, length, run) }

func run(r request) (any, error) {
	switch r.Op {
	case "now":
		return guest.Now().UnixMilli(), nil
	case "http":
		resp, err := guest.HTTPDo(guest.HTTPRequest{URL: r.URL, Headers: map[string][]string{"X-Test": {"1"}}, Solver: r.Solver})
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": resp.Status, "body": string(resp.Body), "url": resp.URL}, nil
	case "kv_put":
		return nil, guest.KVPut(r.Key, []byte(r.Value), 0)
	case "kv_big":
		return nil, guest.KVPut(r.Key, []byte(strings.Repeat("x", r.Size)), time.Hour)
	case "kv_get":
		value, ok, err := guest.KVGet(r.Key)
		return map[string]any{"found": ok, "value": string(value)}, err
	case "kv_delete":
		return nil, guest.KVDelete(r.Key)
	case "cache":
		if err := guest.CacheSet(r.Key, []byte(r.Value), time.Minute); err != nil {
			return nil, err
		}
		value, ok, err := guest.CacheGet(r.Key)
		return map[string]any{"found": ok, "value": string(value)}, err
	case "settings":
		var v map[string]any
		return v, guest.Settings(&v)
	case "session":
		return nil, guest.SessionSet(map[string]string{"sid": "1"})
	case "log":
		return nil, guest.Log("info", r.Value)
	case "regex":
		return guest.RegexFind(r.Args["pattern"], r.Args["input"], guest.RegexOptions{All: true})
	case "replace":
		return guest.RegexReplace(r.Args["pattern"], r.Args["input"], r.Args["replacement"])
	case "html":
		return guest.HTMLSelect(r.Args["doc"], r.Args["css"])
	case "parse":
		var v map[string]any
		return v, guest.ParseRelease(r.Args["title"], r.Args["kind"], &v)
	case "parse_raw":
		var v json.RawMessage
		return v, guest.ParseRelease(r.Args["title"], r.Args["kind"], &v)
	case "archive":
		entries, err := guest.ArchiveList(r.Data)
		if err != nil {
			return nil, err
		}
		data, err := guest.ArchiveRead(r.Data, r.Key)
		return map[string]any{"entries": entries, "data": string(data)}, err
	case "captcha":
		return guest.CaptchaSolve("recaptcha", "k", "https://example.org/")
	case "trap":
		panic("synthetic trap")
	case "count":
		calls++
		return calls, nil
	case "sleep":
		time.Sleep(time.Duration(r.Size) * time.Millisecond)
		return configured, nil
	case "big":
		// Exercises result_take: a response larger than the SDK's buffer.
		return guest.RegexReplace("^", strings.Repeat("y", r.Size), "")
	}
	return nil, errors.New("unknown op")
}
