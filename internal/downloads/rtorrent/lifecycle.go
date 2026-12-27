package rtorrent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"io"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// value is one decoded XML-RPC value. Only the types this adapter reads are
// kept: strings, integers and arrays. A struct is recorded as a fault marker.
type value struct {
	kind  string // "string", "int", "array" or "struct"
	text  string
	items []value
	// wide is set for the 64-bit i8 wire type.
	wide bool
}

type xmlValue struct {
	String *string   `xml:"string"`
	Int    *string   `xml:"int"`
	I4     *string   `xml:"i4"`
	I8     *string   `xml:"i8"`
	Array  *xmlArray `xml:"array"`
	Struct *struct{} `xml:"struct"`
	Text   string    `xml:",chardata"`
}

type xmlArray struct {
	Values []xmlValue `xml:"data>value"`
}

func (v xmlValue) decode(depth int) (value, error) {
	if depth > 4 {
		return value{}, ErrResponse
	}
	set := 0
	for _, present := range []bool{v.String != nil, v.Int != nil, v.I4 != nil, v.I8 != nil, v.Array != nil, v.Struct != nil} {
		if present {
			set++
		}
	}
	switch {
	case set > 1:
		return value{}, ErrResponse
	case v.String != nil:
		return value{kind: "string", text: *v.String}, nil
	case v.Int != nil:
		return value{kind: "int", text: strings.TrimSpace(*v.Int)}, nil
	case v.I4 != nil:
		return value{kind: "int", text: strings.TrimSpace(*v.I4)}, nil
	case v.I8 != nil:
		return value{kind: "int", text: strings.TrimSpace(*v.I8), wide: true}, nil
	case v.Struct != nil:
		return value{kind: "struct"}, nil
	case v.Array != nil:
		out := value{kind: "array", items: make([]value, 0, len(v.Array.Values))}
		for _, item := range v.Array.Values {
			decoded, err := item.decode(depth + 1)
			if err != nil {
				return value{}, err
			}
			out.items = append(out.items, decoded)
		}
		return out, nil
	default:
		// A bare value is a string.
		return value{kind: "string", text: v.Text}, nil
	}
}

// parseValue decodes a single-value reply. A fault is ErrRejected.
func parseValue(data []byte) (value, error) {
	var reply struct {
		XMLName xml.Name   `xml:"methodResponse"`
		Params  []xmlValue `xml:"params>param>value"`
		Fault   *xmlValue  `xml:"fault>value"`
	}
	d := xml.NewDecoder(bytes.NewReader(data))
	if err := d.Decode(&reply); err != nil {
		return value{}, ErrResponse
	}
	for {
		t, err := d.Token()
		if err == io.EOF {
			break
		}
		if ch, ok := t.(xml.CharData); err != nil || !ok || len(bytes.TrimSpace(ch)) != 0 {
			return value{}, ErrResponse
		}
	}
	if reply.Fault != nil {
		return value{}, ErrRejected
	}
	if len(reply.Params) != 1 {
		return value{}, ErrResponse
	}
	return reply.Params[0].decode(0)
}

func (v value) integer() (int64, error) {
	if v.kind != "int" {
		return 0, ErrResponse
	}
	n, err := strconv.ParseInt(v.text, 10, 64)
	if err != nil {
		return 0, ErrResponse
	}
	return n, nil
}

func (v value) boolean() (bool, error) {
	n, err := v.integer()
	if err != nil || (n != 0 && n != 1) {
		return false, ErrResponse
	}
	return n == 1, nil
}

func escape(s string) string {
	var b strings.Builder
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

func stringParam(s string) string {
	return "<param><value><string>" + escape(s) + "</string></value></param>"
}

// Status is one torrent of a lifecycle listing. Paths are daemon-side.
// Message is the daemon's diagnostic text, often a temporary tracker
// warning; it never fails the torrent by itself, and only its tracker form is
// classified into a tracker status (DLD-005).
type Status struct {
	// SavePath is d.directory_base, the directory the load set. Name is the
	// torrent's top-level entry under it.
	Hash, Marker, SavePath, Name, Message       string
	Meta, Started, Active, Checking, HashFailed bool
	Complete, Private                           bool
	CompletedBytes, SizeBytes, LeftBytes        int64
	// Ratio is the share ratio. FinishedAt is zero until the download
	// completes. Seeds and Peers come from the connected swarm.
	Ratio        float64
	FinishedAt   time.Time
	Seeds, Peers int64
	// DownRate and UpRate are in bytes per second. rTorrent 0.9.8 has no
	// last-activity getter, so none is reported.
	DownRate, UpRate int64
}

var statusGetters = [...]string{
	"d.hash", "d.custom1", "d.directory_base", "d.name", "d.message", "d.is_meta", "d.state", "d.is_active",
	"d.is_hash_checking", "d.hashing_failed", "d.complete", "d.is_private", "d.completed_bytes", "d.size_bytes",
	"d.left_bytes", "d.ratio", "d.timestamp.finished", "d.peers_complete", "d.peers_accounted", "d.down.rate", "d.up.rate",
}

// ErrNotFound reports a hash the daemon does not have.
var ErrNotFound = errors.New("rTorrent has no torrent with the hash")

// Status reads every lifecycle getter for one hash in a single
// system.multicall. A missing hash is ErrNotFound.
func (c *Client) Status(ctx context.Context, hash string) (Status, error) {
	if !hashPattern.MatchString(hash) {
		return Status{}, ErrHash
	}
	target := strings.ToUpper(hash)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Probe the hash first so that an absent torrent is not a fault inside
	// the multicall, which cannot be told apart from other faults.
	raw, err := c.exchange(ctx, "<methodCall><methodName>d.hash</methodName><params>"+stringParam(target)+"</params></methodCall>")
	if err != nil {
		return Status{}, err
	}
	if missingHash(raw) {
		return Status{}, ErrNotFound
	}
	var calls strings.Builder
	for _, getter := range statusGetters {
		calls.WriteString("<value><struct><member><name>methodName</name><value><string>" + getter +
			"</string></value></member><member><name>params</name><value><array><data><value><string>" + target +
			"</string></value></data></array></value></member></struct></value>")
	}
	data, err := c.exchange(ctx, "<methodCall><methodName>system.multicall</methodName><params><param><value><array><data>"+
		calls.String()+"</data></array></value></param></params></methodCall>")
	if err != nil {
		return Status{}, err
	}
	reply, err := parseValue(data)
	if err != nil {
		return Status{}, err
	}
	if reply.kind != "array" || len(reply.items) != len(statusGetters) {
		return Status{}, ErrResponse
	}
	results := make(map[string]value, len(statusGetters))
	for i, item := range reply.items {
		if item.kind == "struct" {
			// A fault for one getter: the torrent was erased between calls,
			// or the getter is unavailable.
			return Status{}, ErrRejected
		}
		if item.kind != "array" || len(item.items) != 1 {
			return Status{}, ErrResponse
		}
		results[statusGetters[i]] = item.items[0]
	}
	return decodeStatus(results, hash)
}

func decodeStatus(r map[string]value, hash string) (Status, error) {
	var s Status
	text := func(name string) (string, error) {
		if r[name].kind != "string" {
			return "", ErrResponse
		}
		return r[name].text, nil
	}
	var err error
	var got string
	if got, err = text("d.hash"); err != nil || !strings.EqualFold(got, hash) {
		return Status{}, ErrResponse
	}
	s.Hash = strings.ToLower(hash)
	if s.Marker, err = text("d.custom1"); err != nil {
		return Status{}, err
	}
	if s.Message, err = text("d.message"); err != nil {
		return Status{}, err
	}
	for name, into := range map[string]*bool{"d.is_meta": &s.Meta, "d.state": &s.Started, "d.is_active": &s.Active,
		"d.is_hash_checking": &s.Checking, "d.hashing_failed": &s.HashFailed, "d.complete": &s.Complete, "d.is_private": &s.Private} {
		if *into, err = r[name].boolean(); err != nil {
			return Status{}, err
		}
	}
	// v0.9.8 can narrow numbers to xmlrpc_int32 on builds lacking i8.
	// Byte counts require the 64-bit wire type to avoid wrapped values.
	for name, into := range map[string]*int64{"d.completed_bytes": &s.CompletedBytes, "d.size_bytes": &s.SizeBytes,
		"d.left_bytes": &s.LeftBytes, "d.peers_complete": &s.Seeds, "d.peers_accounted": &s.Peers,
		"d.down.rate": &s.DownRate, "d.up.rate": &s.UpRate} {
		v := r[name]
		if *into, err = v.integer(); err != nil || *into < 0 || (strings.HasSuffix(name, "_bytes") && !v.wide) {
			return Status{}, ErrResponse
		}
	}
	ratio, err := r["d.ratio"].integer()
	if err != nil || ratio < 0 {
		return Status{}, ErrResponse
	}
	s.Ratio = float64(ratio) / 1000
	finished, err := r["d.timestamp.finished"].integer()
	if err != nil || finished < 0 {
		return Status{}, ErrResponse
	}
	if finished > 0 {
		s.FinishedAt = time.Unix(finished, 0).UTC()
	}
	// The load command sets the directory, also for a magnet that is still
	// fetching metadata. Its name is known only after the metadata arrives.
	directory := r["d.directory_base"]
	if s.SavePath, err = (scalar{directory.kind, directory.text}).absolutePath(); err != nil {
		return Status{}, err
	}
	if !s.Meta {
		if s.Name, err = text("d.name"); err != nil {
			return Status{}, err
		}
	}
	if s.CompletedBytes > s.SizeBytes || (s.Complete && s.CompletedBytes != s.SizeBytes) {
		return Status{}, ErrResponse
	}
	s.Complete = s.Complete && !s.Checking && !s.Meta
	return s, nil
}

// Hashes lists the info hashes in the main view, in lowercase.
func (c *Client) Hashes(ctx context.Context) ([]string, error) {
	data, err := c.exchange(ctx, "<methodCall><methodName>download_list</methodName><params>"+stringParam("")+stringParam("main")+"</params></methodCall>")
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
	hashes := make([]string, 0, len(reply.items))
	for _, item := range reply.items {
		if item.kind != "string" || !hashPattern.MatchString(item.text) {
			return nil, ErrResponse
		}
		hashes = append(hashes, strings.ToLower(item.text))
	}
	return hashes, nil
}

// FreeSpace reports the free disk space that rTorrent sees for the first
// torrent saved under root, and that torrent's directory. rTorrent 0.9.8 has
// no daemon-wide free-space getter, only d.free_diskspace for a torrent's
// directory, so with no torrent under root it returns ErrNotFound.
func (c *Client) FreeSpace(ctx context.Context, root string) (string, int64, error) {
	if !safeRoot.MatchString(root) || path.Clean(root) != root {
		return "", 0, ErrConfig
	}
	data, err := c.exchange(ctx, "<methodCall><methodName>d.multicall2</methodName><params>"+stringParam("")+stringParam("main")+
		stringParam("d.directory_base=")+stringParam("d.free_diskspace=")+"</params></methodCall>")
	if err != nil {
		return "", 0, err
	}
	reply, err := parseValue(data)
	if err != nil {
		return "", 0, err
	}
	if reply.kind != "array" {
		return "", 0, ErrResponse
	}
	for _, row := range reply.items {
		if row.kind != "array" || len(row.items) != 2 || row.items[0].kind != "string" {
			return "", 0, ErrResponse
		}
		dir := row.items[0].text
		if !strings.HasPrefix(dir, root+"/") || path.Clean(dir) != dir {
			continue
		}
		free, err := row.items[1].integer()
		if err != nil || free < 0 || !row.items[1].wide {
			return "", 0, ErrResponse
		}
		return dir, free, nil
	}
	return "", 0, ErrNotFound
}

// Erase removes a torrent from the daemon. rTorrent never deletes payload
// data itself. An absent torrent is already erased.
func (c *Client) Erase(ctx context.Context, hash string) error {
	if !hashPattern.MatchString(hash) {
		return ErrHash
	}
	data, err := c.exchange(ctx, "<methodCall><methodName>d.erase</methodName><params>"+stringParam(strings.ToUpper(hash))+"</params></methodCall>")
	if err != nil {
		return err
	}
	if missingHash(data) {
		return nil
	}
	v, err := parseValue(data)
	if err != nil {
		return err
	}
	if n, err := v.integer(); err != nil || n != 0 {
		return ErrResponse
	}
	return nil
}

// AddMagnetStarted loads and starts a magnet URI under root/attempt. The
// daemon must not already have the hash. The marker read-back proves that
// this load created the torrent; until metadata arrives it has no paths.
func (c *Client) AddMagnetStarted(ctx context.Context, uri, hash, root, attempt string) (string, error) {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "magnet" || !hashPattern.MatchString(hash) || len(uri) > 8192 || strings.IndexFunc(uri, unicode.IsControl) >= 0 ||
		!attemptID.MatchString(attempt) || !safeRoot.MatchString(root) || path.Clean(root) != root || len(root) > 2048 {
		return "", ErrConfig
	}
	target := strings.ToUpper(hash)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pre, err := c.exchange(ctx, "<methodCall><methodName>d.hash</methodName><params>"+stringParam(target)+"</params></methodCall>")
	if err != nil {
		return "", err
	}
	if !missingHash(pre) {
		return "", ErrExists
	}
	marker := "bonnyread-" + attempt + "-" + rand.Text()
	body := "<methodCall><methodName>load.start</methodName><params>" + stringParam("") + stringParam(uri) +
		stringParam("d.directory_base.set="+path.Join(root, attempt)) + stringParam("d.custom1.set="+marker) + "</params></methodCall>"
	ack, err := c.post(ctx, body)
	if err != nil {
		return "", errors.Join(ErrUnconfirmed, err)
	}
	if flag, err := ack.flag(); err != nil || flag {
		return "", ErrUnconfirmed
	}
	for i := 0; i < 5; i++ {
		raw, err := c.exchange(ctx, "<methodCall><methodName>d.custom1</methodName><params>"+stringParam(target)+"</params></methodCall>")
		if err != nil {
			return "", errors.Join(ErrUnconfirmed, err)
		}
		if !missingHash(raw) {
			got, err := parseReply(raw)
			if err != nil || got.kind != "string" || got.text != marker {
				return "", ErrUnconfirmed
			}
			return strings.ToLower(hash), nil
		}
		select {
		case <-ctx.Done():
			return "", errors.Join(ErrUnconfirmed, ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
	return "", ErrUnconfirmed
}
