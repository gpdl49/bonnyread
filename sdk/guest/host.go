package guest

import (
	"encoding/json"
	"errors"
	"time"
)

// Host functions (docs/spec/12-platform.md PLT-147). Each wrapper encodes a
// JSON request, calls the import in module bonny and decodes the response.
// The host checks every call against the plug-in's approved grants; a refused
// grant, an unconfigured service or a failed operation returns a *HostError
// and leaves the instance usable.
//
// Calling convention: the guest passes a response buffer. A response that
// fits is written there; a larger one stays pending on the host until the
// guest allocates its full length and calls result_take, so an operation
// never runs twice.

// HostError is an error message returned by a host function.
type HostError struct {
	Function string
	Message  string
}

func (e *HostError) Error() string { return "host " + e.Function + ": " + e.Message }

// scratch is the reusable response buffer. An instance is single-threaded.
var scratch = make([]byte, 16<<10)

func invoke(name string, request any, response any) error {
	req, err := json.Marshal(request)
	if err != nil {
		return errors.New("encode host request: " + err.Error())
	}
	packed := rawCall(name, req, scratch)
	length := uint32(packed)
	failed := length&errorFlag != 0
	length &^= errorFlag
	var data []byte
	if int(length) <= len(scratch) {
		data = scratch[:length]
	} else {
		data = make([]byte, length)
		if !rawTake(data) {
			return &HostError{Function: name, Message: "pending response unavailable"}
		}
	}
	if failed {
		return &HostError{Function: name, Message: string(data)}
	}
	if response == nil {
		return nil
	}
	if err := json.Unmarshal(data, response); err != nil {
		return errors.New("decode host response: " + err.Error())
	}
	return nil
}

// Now returns the host's wall clock (now_ms).
func Now() time.Time { return time.UnixMilli(rawNow()) }

// HTTPRequest is the input of http_do. Hosts must be in the approved
// allow-list, including every redirect hop. Cookies are kept by the host in a
// per-configuration jar; Cookie, Host and hop-by-hop headers are ignored.
type HTTPRequest struct {
	Method  string              `json:"method,omitempty"`
	URL     string              `json:"url"`
	Headers map[string][]string `json:"headers,omitempty"`
	Body    []byte              `json:"body,omitempty"`
	// Solver asks for the Cloudflare solver path (grant cloudflare).
	Solver bool `json:"solver,omitempty"`
}

// HTTPResponse is the output of http_do. URL is the final URL after
// redirects.
type HTTPResponse struct {
	Status  int                 `json:"status"`
	URL     string              `json:"url"`
	Headers map[string][]string `json:"headers"`
	Body    []byte              `json:"body"`
}

// HTTPDo sends a request through the host's HTTP client (grant http).
func HTTPDo(req HTTPRequest) (*HTTPResponse, error) {
	var resp HTTPResponse
	if err := invoke("http_do", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

type valueResponse struct {
	Found bool   `json:"found"`
	Value []byte `json:"value"`
}

type keyRequest struct {
	Key string `json:"key"`
}

type putRequest struct {
	Key   string `json:"key"`
	Value []byte `json:"value"`
	TTLMS int64  `json:"ttl_ms,omitempty"`
}

// KVGet reads a key from the configuration's persistent store (grant kv).
func KVGet(key string) ([]byte, bool, error) {
	var resp valueResponse
	err := invoke("kv_get", keyRequest{key}, &resp)
	return resp.Value, resp.Found, err
}

// KVPut writes a key; ttl zero keeps it until deleted. The host rejects a
// write beyond the granted quota_kb.
func KVPut(key string, value []byte, ttl time.Duration) error {
	return invoke("kv_put", putRequest{key, value, ttl.Milliseconds()}, nil)
}

// KVDelete removes a key.
func KVDelete(key string) error { return invoke("kv_delete", keyRequest{key}, nil) }

// CacheGet reads the node-local cache. Entries may be evicted at any time.
func CacheGet(key string) ([]byte, bool, error) {
	var resp valueResponse
	err := invoke("cache_get", keyRequest{key}, &resp)
	return resp.Value, resp.Found, err
}

// CacheSet stores a value of at most 1 MiB in the node-local cache.
func CacheSet(key string, value []byte, ttl time.Duration) error {
	return invoke("cache_set", putRequest{key, value, ttl.Milliseconds()}, nil)
}

// Settings decodes this configuration's settings and credentials into v.
func Settings(v any) error { return invoke("settings_get", struct{}{}, v) }

// SessionGet decodes the indexer's shared tracker session into v (indexer
// plug-ins only).
func SessionGet(v any) error { return invoke("session_get", struct{}{}, v) }

// SessionSet replaces the indexer's shared tracker session.
func SessionSet(v any) error {
	value, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return invoke("session_set", map[string]json.RawMessage{"value": value}, nil)
}

// Log writes a rate-limited host log line tagged with the plug-in id. Level
// is debug, info, warn or error.
func Log(level, msg string) error {
	return invoke("log", map[string]string{"level": level, "msg": msg}, nil)
}

// RegexGroup is one capture group of a match. Indexes are in runes.
type RegexGroup struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Index int    `json:"index"`
	OK    bool   `json:"ok"`
}

// RegexMatch is one match. Groups[0] is the whole match.
type RegexMatch struct {
	Index  int          `json:"index"`
	Value  string       `json:"value"`
	Groups []RegexGroup `json:"groups"`
}

// RegexOptions selects case folding and whether to return every match.
type RegexOptions struct {
	IgnoreCase bool
	All        bool
}

// RegexFind matches a .NET-syntax pattern host-side with the platform
// timeout. Use it instead of regexp loops in the guest (D27).
func RegexFind(pattern, input string, opts RegexOptions) ([]RegexMatch, error) {
	var resp struct {
		Matches []RegexMatch `json:"matches"`
	}
	err := invoke("regex_match", map[string]any{
		"pattern": pattern, "input": input, "ignore_case": opts.IgnoreCase, "all": opts.All,
	}, &resp)
	return resp.Matches, err
}

// RegexReplace replaces every match using .NET substitution syntax.
func RegexReplace(pattern, input, replacement string) (string, error) {
	var resp struct {
		Output string `json:"output"`
	}
	err := invoke("regex_replace", map[string]string{"pattern": pattern, "input": input, "replacement": replacement}, &resp)
	return resp.Output, err
}

// HTMLNode is one element selected by HTMLSelect.
type HTMLNode struct {
	Text  string            `json:"text"`
	HTML  string            `json:"html"`
	Attrs map[string]string `json:"attrs"`
}

// HTMLSelect parses doc host-side and returns elements matching css.
func HTMLSelect(doc, css string) ([]HTMLNode, error) {
	var resp struct {
		Nodes []HTMLNode `json:"nodes"`
	}
	err := invoke("html_select", map[string]string{"doc": doc, "css": css}, &resp)
	return resp.Nodes, err
}

// ParseRelease runs the core release parser; kind is "tv" or "movie". The
// result is the parser's JSON form, decoded into v.
func ParseRelease(title, kind string, v any) error {
	return invoke("parse_release", map[string]string{"title": title, "kind": kind}, v)
}

// ArchiveEntry describes one archive member.
type ArchiveEntry struct {
	Name string `json:"name"`
	Size uint64 `json:"size"`
	Dir  bool   `json:"dir"`
}

// ArchiveList lists a zip, RAR or 7z archive host-side (grant archives). The
// host detects the format from the content. Encrypted archives are refused.
func ArchiveList(data []byte) ([]ArchiveEntry, error) {
	var resp struct {
		Entries []ArchiveEntry `json:"entries"`
	}
	err := invoke("archive_list", map[string][]byte{"data": data}, &resp)
	return resp.Entries, err
}

// ArchiveRead extracts one member host-side (grant archives).
func ArchiveRead(data []byte, name string) ([]byte, error) {
	var resp struct {
		Data []byte `json:"data"`
	}
	err := invoke("archive_read", map[string]any{"data": data, "name": name}, &resp)
	return resp.Data, err
}

// CaptchaSolve asks the configured captcha service for a token (grant
// captcha).
func CaptchaSolve(kind, siteKey, pageURL string) (string, error) {
	var resp struct {
		Token string `json:"token"`
	}
	err := invoke("captcha_solve", map[string]string{"kind": kind, "site_key": siteKey, "page_url": pageURL}, &resp)
	return resp.Token, err
}
