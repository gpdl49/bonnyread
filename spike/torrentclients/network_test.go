package torrentclients

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func decodeJSON(t *testing.T, body io.Reader, value any) {
	t.Helper()
	if err := json.NewDecoder(body).Decode(value); err != nil {
		t.Error("invalid test RPC JSON")
	}
}

func socksRelay(t *testing.T, target string) (string, *atomic.Int32) {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	requireCall(t, "SOCKS listen", err)
	t.Cleanup(func() { listener.Close() })
	hits := new(atomic.Int32)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go relaySOCKS(conn, target, hits)
		}
	}()
	return listener.Addr().String(), hits
}

func relaySOCKS(conn net.Conn, target string, hits *atomic.Int32) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	var greeting [3]byte
	if _, err := io.ReadFull(conn, greeting[:]); err != nil || greeting != [3]byte{5, 1, 0} {
		return
	}
	if _, err := conn.Write([]byte{5, 0}); err != nil {
		return
	}
	// This relay serves only the IPv4-loopback TLS fixture.
	var request [10]byte
	if _, err := io.ReadFull(conn, request[:]); err != nil || !bytes.Equal(request[:8], []byte{5, 1, 0, 1, 127, 0, 0, 1}) {
		return
	}
	targetAddr, err := net.ResolveTCPAddr("tcp4", target)
	if err != nil || int(binary.BigEndian.Uint16(request[8:])) != targetAddr.Port {
		return
	}
	upstream, err := net.DialTimeout("tcp4", target, time.Second)
	if err != nil {
		return
	}
	defer upstream.Close()
	if _, err := conn.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 0}); err != nil {
		return
	}
	hits.Add(1)
	go func() { _, _ = io.Copy(upstream, conn) }()
	_, _ = io.Copy(conn, upstream)
}

func connectDelugeWeb(t *testing.T, endpoint string) {
	t.Helper()
	jar, err := cookiejar.New(nil)
	requireCall(t, "Deluge cookie jar", err)
	c := &http.Client{Jar: jar, Timeout: 2 * time.Second}
	call := func(method string, params ...any) (json.RawMessage, error) {
		if params == nil {
			params = []any{}
		}
		body, err := json.Marshal(map[string]any{"method": method, "params": params, "id": 1})
		if err != nil {
			return nil, err
		}
		resp, err := c.Post(endpoint+"/json", "application/json", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		var reply struct {
			Result json.RawMessage
			Error  json.RawMessage
		}
		err = json.NewDecoder(resp.Body).Decode(&reply)
		if err != nil || len(reply.Error) > 0 && string(reply.Error) != "null" {
			return nil, errEvidence
		}
		return reply.Result, nil
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		ok, err := call("auth.login", webPassword)
		if err == nil && string(ok) == "true" {
			connected, err := call("web.connected")
			if err == nil && string(connected) == "true" {
				return
			}
			result, err := call("web.get_hosts")
			var hosts [][]json.RawMessage
			if err == nil && json.Unmarshal(result, &hosts) == nil && len(hosts) == 1 && len(hosts[0]) > 0 {
				_, _ = call("web.connect", hosts[0][0])
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatal("Deluge Web failed to connect to its disposable daemon")
}

func liveDelugeLibrary(t *testing.T, observer backend) {
	t.Helper()
	t.Run("library", func(t *testing.T) {
		c := dLibrary(58846, nil)
		requireCall(t, "daemon connect", c.probe(t.Context()))
		t.Run("lifecycle", func(t *testing.T) { lifecycle(t, c, nil) })
		t.Run("lost-add", func(t *testing.T) {
			port, attempts, replies := delugeRelay(t)
			c := dLibrary(port, nil)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			requireCall(t, "daemon connect through TLS relay", c.probe(ctx))
			f := synthetic(t.Name())
			defer func() { _ = observer.remove(ctx, f) }()
			err := c.add(ctx, f)
			present := awaitPresent(ctx, observer, f, true)
			t.Logf("add attempts=%d upstream replies=%d caller returned error=%t hash and path observed=%t", attempts.Load(), replies.Load(), err != nil, present)
			if attempts.Load() != 1 || replies.Load() != 1 || err == nil || !present {
				t.Error("uncertain add contract failed")
			}
		})
	})
}

func delugeRelay(t *testing.T) (uint, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	// Reuse the Go test server's ephemeral TLS configuration and test cert.
	certSource := httptest.NewTLSServer(nil)
	config := certSource.TLS.Clone()
	certSource.Close()
	listener, err := tls.Listen("tcp4", "127.0.0.1:0", config)
	requireCall(t, "Deluge TLS relay", err)
	t.Cleanup(func() { listener.Close() })
	attempts, replies := new(atomic.Int32), new(atomic.Int32)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go relayDeluge(conn, attempts, replies)
		}
	}()
	return uint(listener.Addr().(*net.TCPAddr).Port), attempts, replies
}

func delugeFrame(r io.Reader) ([]byte, error) {
	var head [5]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(head[1:])
	if n > 2<<20 {
		return nil, errors.New("oversize test frame")
	}
	frame := make([]byte, len(head)+int(n))
	copy(frame, head[:])
	_, err := io.ReadFull(r, frame[len(head):])
	return frame, err
}

func relayDeluge(conn net.Conn, attempts, replies *atomic.Int32) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	// This test-only relay dials the daemon in the same network namespace.
	upstream, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp4", "127.0.0.1:58846", &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer upstream.Close()
	_ = upstream.SetDeadline(time.Now().Add(20 * time.Second))
	for {
		frame, err := delugeFrame(conn)
		if err != nil {
			return
		}
		z, err := zlib.NewReader(bytes.NewReader(frame[5:]))
		if err != nil {
			return
		}
		clear, err := io.ReadAll(io.LimitReader(z, 2<<20))
		z.Close()
		if err != nil {
			return
		}
		add := bytes.Contains(clear, []byte("core.add_torrent_file"))
		if add {
			attempts.Add(1)
		}
		if _, err := upstream.Write(frame); err != nil {
			return
		}
		reply, err := delugeFrame(upstream)
		if err != nil {
			return
		}
		if add && replies.Add(1) == 1 {
			return
		}
		if _, err := conn.Write(reply); err != nil {
			return
		}
	}
}
