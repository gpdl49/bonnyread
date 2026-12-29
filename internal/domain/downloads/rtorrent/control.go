package rtorrent

import (
	"context"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// File is one file of a torrent. Path is relative to the save path, so a
// multi-file torrent's paths begin with the torrent name, as in its metainfo.
type File struct {
	Index    int
	Path     string
	Size     int64
	Priority int64 // 0 is skipped
}

// skipBatch bounds one SkipFiles request well inside rTorrent's XML-RPC size
// limit.
const skipBatch = 500

// Stop stops one torrent (d.stop). A missing hash is ErrNotFound.
func (c *Client) Stop(ctx context.Context, hash string) error {
	return c.control(ctx, "d.stop", hash)
}

// Start starts one torrent again (d.start). A missing hash is ErrNotFound.
func (c *Client) Start(ctx context.Context, hash string) error {
	return c.control(ctx, "d.start", hash)
}

// Reannounce announces one torrent to its trackers now
// (d.tracker_announce). A missing hash is ErrNotFound.
func (c *Client) Reannounce(ctx context.Context, hash string) error {
	return c.control(ctx, "d.tracker_announce", hash)
}

func (c *Client) control(ctx context.Context, method, hash string) error {
	if !hashPattern.MatchString(hash) {
		return ErrHash
	}
	v, err := c.targeted(ctx, method, strings.ToUpper(hash))
	if err != nil {
		return err
	}
	if n, err := v.integer(); err != nil || n != 0 {
		return ErrResponse
	}
	return nil
}

// targeted calls one command whose only argument is the target hash.
func (c *Client) targeted(ctx context.Context, method, target string) (value, error) {
	data, err := c.exchange(ctx, "<methodCall><methodName>"+method+"</methodName><params>"+stringParam(target)+"</params></methodCall>")
	if err != nil {
		return value{}, err
	}
	if missingHash(data) {
		return value{}, ErrNotFound
	}
	return parseValue(data)
}

// Files lists one torrent's files (DLD-064). A magnet that is still fetching
// metadata has none.
func (c *Client) Files(ctx context.Context, hash string) ([]File, error) {
	if !hashPattern.MatchString(hash) {
		return nil, ErrHash
	}
	target := strings.ToUpper(hash)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	flag := func(method string) (bool, error) {
		v, err := c.targeted(ctx, method, target)
		if err != nil {
			return false, err
		}
		return v.boolean()
	}
	meta, err := flag("d.is_meta")
	if err != nil {
		return nil, err
	}
	if meta {
		return []File{}, nil
	}
	multi, err := flag("d.is_multi_file")
	if err != nil {
		return nil, err
	}
	prefix := ""
	if multi {
		name, err := c.targeted(ctx, "d.name", target)
		if err != nil {
			return nil, err
		}
		if name.kind != "string" || !safeRelative(name.text) || strings.Contains(name.text, "/") {
			return nil, ErrResponse
		}
		prefix = name.text + "/"
	}
	data, err := c.exchange(ctx, "<methodCall><methodName>f.multicall</methodName><params>"+stringParam(target)+stringParam("")+
		stringParam("f.path=")+stringParam("f.size_bytes=")+stringParam("f.priority=")+"</params></methodCall>")
	if err != nil {
		return nil, err
	}
	reply, err := parseValue(data)
	if err != nil {
		return nil, err
	}
	if reply.kind != "array" {
		return nil, ErrResponse
	}
	files := make([]File, 0, len(reply.items))
	for i, row := range reply.items {
		if row.kind != "array" || len(row.items) != 3 || row.items[0].kind != "string" || !safeRelative(row.items[0].text) {
			return nil, ErrResponse
		}
		size, err := row.items[1].integer()
		if err != nil || size < 0 || !row.items[1].wide {
			return nil, ErrResponse
		}
		priority, err := row.items[2].integer()
		if err != nil || priority < 0 || priority > 2 {
			return nil, ErrResponse
		}
		files = append(files, File{Index: i, Path: prefix + row.items[0].text, Size: size, Priority: priority})
	}
	return files, nil
}

func safeRelative(name string) bool {
	return name != "" && name != "." && name != ".." && !path.IsAbs(name) && path.Clean(name) == name &&
		!strings.HasPrefix(name, "../") && strings.IndexFunc(name, unicode.IsControl) < 0
}

// SkipFiles sets the given file indexes to priority 0 and applies them with
// d.update_priorities (DLD-064). A missing hash is ErrNotFound.
func (c *Client) SkipFiles(ctx context.Context, hash string, indexes []int) error {
	if !hashPattern.MatchString(hash) {
		return ErrHash
	}
	for _, index := range indexes {
		if index < 0 {
			return ErrConfig
		}
	}
	if len(indexes) == 0 {
		return nil
	}
	target := strings.ToUpper(hash)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// Probe the hash first, as Status does.
	if _, err := c.targeted(ctx, "d.hash", target); err != nil {
		return err
	}
	for start := 0; start < len(indexes); start += skipBatch {
		var calls []string
		for _, index := range indexes[start:min(start+skipBatch, len(indexes))] {
			calls = append(calls, multicallEntry("f.priority.set",
				"<value><string>"+target+":f"+strconv.Itoa(index)+"</string></value><value><i4>0</i4></value>"))
		}
		if start+skipBatch >= len(indexes) {
			calls = append(calls, multicallEntry("d.update_priorities", "<value><string>"+target+"</string></value>"))
		}
		if err := c.multicallDone(ctx, calls); err != nil {
			return err
		}
	}
	return nil
}

func multicallEntry(method, params string) string {
	return "<value><struct><member><name>methodName</name><value><string>" + method +
		"</string></value></member><member><name>params</name><value><array><data>" + params +
		"</data></array></value></member></struct></value>"
}

// multicallDone runs commands that all answer 0.
func (c *Client) multicallDone(ctx context.Context, calls []string) error {
	data, err := c.exchange(ctx, "<methodCall><methodName>system.multicall</methodName><params><param><value><array><data>"+
		strings.Join(calls, "")+"</data></array></value></param></params></methodCall>")
	if err != nil {
		return err
	}
	reply, err := parseValue(data)
	if err != nil {
		return err
	}
	if reply.kind != "array" || len(reply.items) != len(calls) {
		return ErrResponse
	}
	for _, item := range reply.items {
		if item.kind == "struct" {
			return ErrRejected
		}
		if item.kind != "array" || len(item.items) != 1 {
			return ErrResponse
		}
		if n, err := item.items[0].integer(); err != nil || n != 0 {
			return ErrResponse
		}
	}
	return nil
}
