// Package testproxy provides local HTTP CONNECT and SOCKS5 fixture proxies.
package testproxy

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"
)

// BlockedTarget reserves a valid loopback destination and drops direct
// connections. The fixture proxy can map this destination to its upstream.
func BlockedTarget(t testing.TB) string {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		<-done
	})
	return listener.Addr().String()
}

// New tunnels requests for target to upstream. They can differ so a test can
// use an origin with no direct listener. Target must be an IPv4 host and port.
func New(t testing.TB, kind, target, upstream string) string {
	t.Helper()
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		t.Fatal(err)
	}
	ip := net.ParseIP(host).To4()
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil || ip == nil {
		t.Fatalf("invalid proxy fixture target %q", target)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var workers sync.WaitGroup
		defer workers.Wait()
		for {
			conn, err := listener.Accept()
			if err != nil {
				if !errors.Is(err, net.ErrClosed) {
					t.Error(err)
				}
				return
			}
			workers.Go(func() {
				defer conn.Close()
				if err := tunnel(conn, kind, target, ip, uint16(number), upstream); err != nil {
					t.Error(err)
				}
			})
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		<-done
	})
	return kind + "://" + listener.Addr().String()
}

func tunnel(conn net.Conn, kind, target string, ip net.IP, port uint16, upstream string) error {
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	reader := bufio.NewReader(conn)
	var reply []byte
	switch kind {
	case "http":
		req, err := http.ReadRequest(reader)
		if err != nil || req.Method != http.MethodConnect || req.Host != target {
			return fmt.Errorf("unexpected HTTP CONNECT request: %v", err)
		}
		reply = []byte("HTTP/1.1 200 Connection Established\r\n\r\n")
	case "socks5":
		if err := socksHandshake(conn, reader, ip, port); err != nil {
			return err
		}
		reply = []byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 0}
	default:
		return errors.New("unknown test proxy kind")
	}
	peer, err := net.DialTimeout("tcp4", upstream, time.Second)
	if err != nil {
		return err
	}
	defer peer.Close()
	if _, err := conn.Write(reply); err != nil {
		return err
	}
	copied := make(chan struct{})
	go func() {
		_, _ = io.Copy(peer, reader)
		_ = peer.Close()
		close(copied)
	}()
	_, _ = io.Copy(conn, peer)
	_ = conn.Close()
	<-copied
	return nil
}

func socksHandshake(conn net.Conn, reader io.Reader, ip net.IP, port uint16) error {
	var greeting [3]byte
	if _, err := io.ReadFull(reader, greeting[:]); err != nil || greeting != [3]byte{5, 1, 0} {
		return fmt.Errorf("unexpected SOCKS5 greeting: %v (%v)", greeting, err)
	}
	if _, err := conn.Write([]byte{5, 0}); err != nil {
		return err
	}
	var command [10]byte
	expected := [10]byte{5, 1, 0, 1}
	copy(expected[4:8], ip)
	binary.BigEndian.PutUint16(expected[8:], port)
	if _, err := io.ReadFull(reader, command[:]); err != nil || command != expected {
		return fmt.Errorf("unexpected SOCKS5 destination: %v (%v)", command, err)
	}
	return nil
}
