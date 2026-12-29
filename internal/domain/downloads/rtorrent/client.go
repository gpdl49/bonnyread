// Package rtorrent reads v1 torrent status and submits paused files through
// an operator-configured HTTP XML-RPC gateway. The fixture contract is 0.9.8.
package rtorrent

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

const Version = "0.9.8"

// maxReply bounds one XML-RPC reply, including a full download_list.
const maxReply = 1 << 20

var (
	ErrConfig   = errors.New("invalid rTorrent HTTP gateway settings")
	ErrVersion  = errors.New("unsupported rTorrent version")
	ErrHash     = errors.New("expected a 40-digit hexadecimal info hash")
	ErrAuth     = errors.New("rTorrent gateway authentication failed")
	ErrRejected = errors.New("rTorrent gateway rejected the request")
	ErrResponse = errors.New("invalid rTorrent XML-RPC response")
	hashPattern = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
)

type Client struct {
	endpoint           string
	http               *httpx.Client
	username, password string
}

// Connect requires the pinned daemon version and XML-RPC introspection for
// d.complete. Basic credentials require HTTPS or a loopback IP endpoint.
func Connect(ctx context.Context, endpoint, username, password string) (*Client, error) {
	c, err := New(endpoint, username, password)
	if err != nil {
		return nil, err
	}
	if err := c.negotiate(ctx); err != nil {
		c.CloseIdleConnections()
		return nil, err
	}
	return c, nil
}

// New validates the gateway settings without contacting the daemon. Call
// Negotiate before relying on the version-specific contract.
func New(endpoint, username, password string) (*Client, error) {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || strings.Contains(endpoint, "#") || u.RawPath != "" ||
		u.Path == "" || path.Clean(u.Path) != u.Path || strings.ContainsAny(u.Path, "\\\r\n") ||
		(username == "") != (password == "") || strings.Contains(username, ":") {
		return nil, ErrConfig
	}
	if username != "" && u.Scheme == "http" && !net.ParseIP(u.Hostname()).IsLoopback() {
		return nil, ErrConfig
	}
	h, err := httpx.New(httpx.Policy{Purpose: "torrent-client", Class: httpx.AdminConfigured, Host: u.Hostname(), MaxResponseBytes: maxReply})
	if err != nil {
		return nil, err
	}
	return &Client{endpoint: endpoint, http: h, username: username, password: password}, nil
}

// Negotiate checks the pinned daemon version and the XML-RPC introspection
// that Connect requires.
func (c *Client) Negotiate(ctx context.Context) error { return c.negotiate(ctx) }

// Keep credentials and gateway paths out of formatted diagnostics.
func (Client) String() string     { return "rTorrent client" }
func (c Client) GoString() string { return c.String() }

func (c *Client) CloseIdleConnections() { c.http.CloseIdleConnections() }

// The first string is the rTorrent target (empty for a global command).
// methodHelp is provided by xmlrpc-c and takes only the registered method name.
const versionCall = "<methodCall><methodName>system.client_version</methodName><params><param><value><string></string></value></param></params></methodCall>"
const helpCall = "<methodCall><methodName>system.methodHelp</methodName><params><param><value><string>d.complete</string></value></param></params></methodCall>"

func (c *Client) negotiate(ctx context.Context) error {
	v, err := c.post(ctx, versionCall)
	if err != nil {
		return err
	}
	if v.kind != "string" || v.text != Version {
		return ErrVersion
	}
	v, err = c.post(ctx, helpCall)
	if err != nil {
		return err
	}
	if v.kind != "string" {
		return ErrResponse
	}
	return nil
}

// Complete returns the daemon's d.complete flag. A missing hash or any other
// RPC fault is an error. The flag has meaning only when err is nil.
func (c *Client) Complete(ctx context.Context, hash string) (bool, error) {
	if !hashPattern.MatchString(hash) {
		return false, ErrHash
	}
	v, err := c.post(ctx, "<methodCall><methodName>d.complete</methodName><params><param><value><string>"+strings.ToUpper(hash)+"</string></value></param></params></methodCall>")
	if err != nil {
		return false, err
	}
	return v.flag()
}

func (v scalar) flag() (bool, error) {
	switch v.kind {
	case "int", "i4", "i8":
		switch v.text {
		case "0":
			return false, nil
		case "1":
			return true, nil
		}
	}
	return false, ErrResponse
}

func (c *Client) post(ctx context.Context, body string) (scalar, error) {
	data, err := c.exchange(ctx, body)
	if err != nil {
		return scalar{}, err
	}
	return parseReply(data)
}

func (c *Client) exchange(ctx context.Context, body string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, strings.NewReader(body))
	if err != nil {
		return nil, ErrConfig
	}
	// A POST can schedule a load. Do not give the HTTP transport a way to
	// rebuild a body that has already been sent.
	req.GetBody = nil
	req.Header.Set("Content-Type", "text/xml")
	if c.username != "" {
		req.SetBasicAuth(c.username, c.password)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, ErrAuth
	case http.StatusOK:
	default:
		return nil, ErrRejected
	}
	return io.ReadAll(res.Body)
}

type scalar struct{ kind, text string }

// Consume the entire single-scalar envelope. Reject extra params, nested
// values and trailing documents. Never include fault strings in diagnostics.
func parseReply(data []byte) (scalar, error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	next := func() (xml.Token, error) {
		for {
			t, err := d.Token()
			if ch, ok := t.(xml.CharData); ok && len(bytes.TrimSpace(ch)) == 0 {
				continue
			}
			return t, err
		}
	}
	t, err := next()
	if pi, ok := t.(xml.ProcInst); ok && pi.Target == "xml" {
		t, err = next()
	}
	envelope := [...]string{"methodResponse", "params", "param", "value"}
	for i, name := range envelope {
		el, ok := t.(xml.StartElement)
		if i == 1 && ok && el.Name == (xml.Name{Local: "fault"}) {
			return scalar{}, ErrRejected
		}
		if err != nil || !ok || el.Name != (xml.Name{Local: name}) {
			return scalar{}, ErrResponse
		}
		t, err = next()
	}
	el, ok := t.(xml.StartElement)
	if err != nil || !ok {
		return scalar{}, ErrResponse
	}
	if el.Name.Space != "" && el.Name != (xml.Name{Space: "http://ws.apache.org/xmlrpc/namespaces/extensions", Local: "i8"}) {
		return scalar{}, ErrResponse
	}
	switch el.Name.Local {
	case "string", "int", "i4", "i8":
	default:
		return scalar{}, ErrResponse
	}
	var value strings.Builder
	for {
		t, err = d.Token()
		if ch, ok := t.(xml.CharData); ok {
			value.Write(ch)
			continue
		}
		if err != nil || t != (xml.EndElement{Name: el.Name}) {
			return scalar{}, ErrResponse
		}
		break
	}
	for i := len(envelope) - 1; i >= 0; i-- {
		t, err = next()
		if err != nil || t != (xml.EndElement{Name: xml.Name{Local: envelope[i]}}) {
			return scalar{}, ErrResponse
		}
	}
	if _, err := next(); err != io.EOF {
		return scalar{}, ErrResponse
	}
	return scalar{el.Name.Local, value.String()}, nil
}
