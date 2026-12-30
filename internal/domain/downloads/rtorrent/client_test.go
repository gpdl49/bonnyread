package rtorrent

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

// Synthetic wire fixtures for rakshasa/rtorrent v0.9.8:
// src/command_local.cc, src/command_download.cc and src/rpc/xmlrpc.cc.
// xmlrpc-c system.methodHelp takes a method name and returns a string,
// including an empty string when there is no help text.
const fixtureHash = "0123456789abcdef0123456789abcdef01234567"

func reply(value string) string {
	return `<?xml version="1.0"?><methodResponse><params><param><value>` + value + "</value></param></params></methodResponse>"
}

type exchange struct {
	method, arg, response string
	status                int
}

func gateway(t *testing.T, steps ...exchange) string {
	t.Helper()
	var count atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(count.Add(1)) - 1
		if i >= len(steps) {
			t.Error("unexpected extra request")
			w.WriteHeader(500)
			return
		}
		want := steps[i]
		if r.Method != "POST" || r.URL.RequestURI() != "/gateway/RPC2" || r.Header.Get("Content-Type") != "text/xml" {
			t.Error("unexpected request method, target or content type")
		}
		if u, p, ok := r.BasicAuth(); !ok || u != "fixture" || p != "synthetic" {
			t.Error("missing fixture authentication")
		}
		var call struct {
			XMLName xml.Name  `xml:"methodCall"`
			Method  string    `xml:"methodName"`
			Args    []*string `xml:"params>param>value>string"`
		}
		if err := xml.NewDecoder(r.Body).Decode(&call); err != nil || call.Method != want.method || len(call.Args) != 1 || *call.Args[0] != want.arg {
			t.Error("unexpected RPC method or arguments")
		}
		w.Header().Set("Content-Type", "text/xml")
		if want.status == 307 {
			w.Header().Set("Location", "/redirect")
		}
		if want.status != 0 {
			w.WriteHeader(want.status)
		}
		io.WriteString(w, want.response)
	}))
	t.Cleanup(func() {
		server.Close()
		if int(count.Load()) != len(steps) {
			t.Errorf("got %d calls, want %d", count.Load(), len(steps))
		}
	})
	return server.URL + "/gateway/RPC2"
}

var version = exchange{"system.client_version", "", reply("<string>0.9.8</string>"), 200}
var help = exchange{"system.methodHelp", "d.complete", reply("<string></string>"), 200}

func TestComplete(t *testing.T) {
	for _, tc := range []struct {
		value    string
		complete bool
		err      error
	}{
		{"<i4>0</i4>", false, nil}, {"<int>1</int>", true, nil}, {"<i8>1</i8>", true, nil},
		{`<ex:i8 xmlns:ex="http://ws.apache.org/xmlrpc/namespaces/extensions">1</ex:i8>`, true, nil},
		{"<i8>2</i8>", false, ErrResponse}, {"<string>1</string>", false, ErrResponse},
	} {
		t.Run(tc.value, func(t *testing.T) {
			endpoint := gateway(t, version, help, exchange{"d.complete", strings.ToUpper(fixtureHash), reply(tc.value), 200})
			c, err := Connect(t.Context(), endpoint, "fixture", "synthetic")
			if err != nil {
				t.Fatal(err)
			}
			defer c.CloseIdleConnections()
			for _, bad := range []string{"", fixtureHash + "0", strings.Repeat("a", 64), fixtureHash + ":f1", strings.Repeat("z", 40)} {
				if _, err := c.Complete(t.Context(), bad); err != ErrHash {
					t.Fatalf("invalid target: %v", err)
				}
			}
			got, err := c.Complete(t.Context(), fixtureHash)
			if got != tc.complete || err != tc.err {
				t.Fatalf("complete = %v, %v", got, err)
			}
		})
	}
}

func TestNegotiationFailures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		steps []exchange
		err   error
	}{
		{"version", []exchange{{version.method, "", reply("<string>0.9.9</string>"), 200}}, ErrVersion},
		{"auth", []exchange{{version.method, "", "synthetic", 401}}, ErrAuth},
		{"redirect", []exchange{{version.method, "", "", 307}}, ErrRejected},
		{"method unavailable", []exchange{version, {help.method, help.arg, "<methodResponse><fault><value><string>synthetic</string></value></fault></methodResponse>", 200}}, ErrRejected},
		{"help type", []exchange{version, {help.method, help.arg, reply("<int>1</int>"), 200}}, ErrResponse},
		{"size", []exchange{{version.method, "", reply("<string>0.9.8</string>") + strings.Repeat(" ", maxReply), 200}}, httpx.ErrResponseTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Connect(t.Context(), gateway(t, tc.steps...), "fixture", "synthetic")
			if c != nil || !errors.Is(err, tc.err) {
				t.Fatalf("unexpected negotiation result: %v", err)
			}
		})
	}
}

func TestInvalidConfig(t *testing.T) {
	for _, u := range []string{"", "scgi://localhost:5000", "unix:///tmp/rpc", "https://host", "https://user:synthetic@host/RPC2", "http://host/RPC2?", "http://host/RPC2#frag", "http://host/foo/../RPC2", "http://host/%2fRPC2"} {
		if _, err := Connect(t.Context(), u, "", ""); err != ErrConfig {
			t.Fatalf("unexpected config result: %v", err)
		}
	}
}

func TestInvalidEnvelope(t *testing.T) {
	for _, s := range []string{reply("<int>1</int>") + reply("<int>1</int>"), reply("<int>1</int><int>0</int>"), reply("<int>1<x/></int>"), reply("<int>1</int>") + "trailing", reply("<int>1</int>")[:80], reply("<int>1</int></value></param><param><value><int>0</int>")} {
		if _, err := parseReply([]byte(s)); err != ErrResponse {
			t.Errorf("invalid envelope returned %v", err)
		}
	}
}

func TestCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Connect(ctx, gateway(t), "fixture", "synthetic"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestFailedLookup(t *testing.T) {
	const fault = "<methodResponse><fault><value><struct><member><name>faultCode</name><value><int>-501</int></value></member><member><name>faultString</name><value><string>synthetic</string></value></member></struct></value></fault></methodResponse>"
	c, err := Connect(t.Context(), gateway(t, version, help, exchange{"d.complete", strings.ToUpper(fixtureHash), fault, 200}), "fixture", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseIdleConnections()
	if got, err := c.Complete(t.Context(), fixtureHash); got || err != ErrRejected {
		t.Fatal("fault did not fail lookup")
	}
	if strings.Contains(fmt.Sprintf("%v %+v %#v", c, c, c), "synthetic") {
		t.Error("client diagnostic contains credential")
	}
}

func TestCredentialSettings(t *testing.T) {
	for _, tc := range []struct{ url, user, password string }{
		{"http://192.0.2.1/RPC2", "fixture", "synthetic"},
		{"https://example.invalid/RPC2", "fixture", ""},
		{"https://example.invalid/RPC2", "", "synthetic"},
		{"https://example.invalid/RPC2", "a:b", "synthetic"},
	} {
		if _, err := Connect(t.Context(), tc.url, tc.user, tc.password); err != ErrConfig {
			t.Errorf("unexpected config result: %v", err)
		}
	}
}

func TestRTorrentClassification(t *testing.T) {
	fault := func(message string) string {
		return strings.Replace(absentFault, "Could not find info-hash.", message, 1)
	}
	for _, tt := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"unavailable", 503, "", ErrRejected},
		{"unauthorised", 401, "", ErrAuth},
		{"gateway not found", 404, "", ErrRejected},
		{"torrent not found", 200, absentFault, ErrNotFound},
		{"rejected", 200, fault("Unknown method"), ErrRejected},
		{"archive text is an RPC rejection", 200, fault("password required to unpack"), ErrRejected},
		{"unknown", 200, "unrecognised reply", ErrResponse},
	} {
		t.Run(tt.name, func(t *testing.T) {
			endpoint := gateway(t, exchange{"d.stop", strings.ToUpper(fixtureHash), tt.body, tt.status})
			client, err := New(endpoint, "fixture", "synthetic")
			if err != nil {
				t.Fatal(err)
			}
			if err := client.Stop(t.Context(), fixtureHash); !errors.Is(err, tt.want) {
				t.Fatalf("stop = %v, want %v", err, tt.want)
			}
		})
	}
}
