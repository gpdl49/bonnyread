package app

import (
	"bufio"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	egressUser     = "fixture-proxy-user"
	egressPassword = "synthetic-proxy:p@ssword"
)

func egressListener(t *testing.T, serve func(net.Conn)) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer workers.Wait()
		for {
			conn, err := listener.Accept()
			if err != nil {
				if !errors.Is(err, net.ErrClosed) {
					t.Error("fixture accept failed")
				}
				return
			}
			workers.Go(func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
				serve(conn)
			})
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})
	return listener
}

// The advertised address rejects every TCP connection. Only the proxy knows
// the backend address. For SOCKS5 a case can instead advertise a DNS name that
// exists solely in the proxy's table.
func guardedEgressTarget(t *testing.T, proxyDNS bool, label string) string {
	t.Helper()
	listener := egressListener(t, func(net.Conn) {
		t.Errorf("direct connection rejected: %s", t.Name())
	})
	if !proxyDNS {
		return listener.Addr().String()
	}
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	return net.JoinHostPort(label+".bonnyread.invalid", port)
}

type egressTestProxy struct {
	url      string
	listener net.Listener
	refuse   atomic.Bool
	attempts atomic.Int32
	targets  map[string]string
	mu       sync.Mutex
	carried  []string
}

func newEgressTestProxy(t *testing.T, kind string, auth bool, targets map[string]string) *egressTestProxy {
	t.Helper()
	p := &egressTestProxy{targets: targets}
	p.listener = egressListener(t, func(conn net.Conn) {
		p.attempts.Add(1)
		reader := bufio.NewReader(conn)
		var target string
		if kind == "http" {
			req, err := http.ReadRequest(reader)
			if err != nil || req.Method != http.MethodConnect {
				t.Error("expected a CONNECT request")
				return
			}
			want := ""
			if auth {
				want = "Basic " + base64.StdEncoding.EncodeToString([]byte(egressUser+":"+egressPassword))
			}
			if req.Header.Get("Proxy-Authorization") != want {
				fmt.Fprint(conn, "HTTP/1.1 407 Proxy Authentication Required\r\nContent-Length: 0\r\n\r\n")
				t.Error("proxy authentication did not match")
				return
			}
			target = req.Host
		} else {
			var err error
			target, err = egressSOCKSTarget(conn, reader, auth)
			if err != nil {
				t.Error(err)
				return
			}
		}
		backend, ok := p.targets[target]
		if !ok || p.refuse.Load() {
			if kind == "http" {
				fmt.Fprintf(conn, "HTTP/1.1 502 Bad Gateway\r\nX-Fixture: %s\r\nContent-Length: 0\r\n\r\n", egressPassword)
			} else {
				_, _ = conn.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
			}
			if !ok {
				t.Error("proxy received an unknown destination")
			}
			return
		}
		upstream, err := net.DialTimeout("tcp4", backend, time.Second)
		if err != nil {
			t.Error("proxy backend connection failed")
			return
		}
		defer upstream.Close()
		p.mu.Lock()
		p.carried = append(p.carried, target)
		p.mu.Unlock()
		if kind == "http" {
			fmt.Fprint(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		} else {
			_, _ = conn.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 0})
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = io.Copy(upstream, reader)
			_ = upstream.Close()
		}()
		_, _ = io.Copy(conn, upstream)
		_ = conn.Close()
		<-done
	})
	p.url = kind + "://" + p.listener.Addr().String()
	return p
}

func (p *egressTestProxy) expectTarget(t *testing.T, target string) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, carried := range p.carried {
		if carried == target {
			return
		}
	}
	t.Error("selected proxy carried no connection to the expected destination")
}

func egressSOCKSTarget(conn net.Conn, r *bufio.Reader, auth bool) (string, error) {
	var greeting [2]byte
	if _, err := io.ReadFull(r, greeting[:]); err != nil || greeting[0] != 5 {
		return "", errors.New("invalid SOCKS5 greeting")
	}
	methods := make([]byte, int(greeting[1]))
	if _, err := io.ReadFull(r, methods); err != nil {
		return "", errors.New("incomplete SOCKS5 methods")
	}
	method := byte(0)
	if auth {
		method = 2
	}
	offered := false
	for _, value := range methods {
		offered = offered || value == method
	}
	if !offered {
		return "", errors.New("required SOCKS5 authentication method was not offered")
	}
	_, _ = conn.Write([]byte{5, method})
	if auth {
		version, err := r.ReadByte()
		if err != nil || version != 1 {
			return "", errors.New("invalid SOCKS5 authentication")
		}
		user, err := egressSOCKSString(r)
		if err != nil {
			return "", err
		}
		password, err := egressSOCKSString(r)
		if err != nil || user != egressUser || password != egressPassword {
			_, _ = conn.Write([]byte{1, 1})
			return "", errors.New("SOCKS5 credentials did not match")
		}
		_, _ = conn.Write([]byte{1, 0})
	}
	var command [4]byte
	if _, err := io.ReadFull(r, command[:]); err != nil || command[0] != 5 || command[1] != 1 || command[2] != 0 {
		return "", errors.New("invalid SOCKS5 CONNECT")
	}
	var host string
	switch command[3] {
	case 1:
		var ip [4]byte
		if _, err := io.ReadFull(r, ip[:]); err != nil {
			return "", errors.New("invalid SOCKS5 IPv4 address")
		}
		host = net.IP(ip[:]).String()
	case 3:
		var err error
		host, err = egressSOCKSString(r)
		if err != nil {
			return "", err
		}
	default:
		return "", errors.New("unexpected SOCKS5 destination address type")
	}
	var port [2]byte
	if _, err := io.ReadFull(r, port[:]); err != nil {
		return "", errors.New("invalid SOCKS5 port")
	}
	return net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(port[:])))), nil
}

func egressSOCKSString(r *bufio.Reader) (string, error) {
	n, err := r.ReadByte()
	if err != nil {
		return "", errors.New("missing SOCKS5 string length")
	}
	data := make([]byte, int(n))
	if _, err := io.ReadFull(r, data); err != nil {
		return "", errors.New("incomplete SOCKS5 string")
	}
	return string(data), nil
}
