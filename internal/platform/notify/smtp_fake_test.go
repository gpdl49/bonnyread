package notify

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"math/big"
	"net"
	"net/textproto"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeSMTP is a small in-process SMTP server for tests. It supports implicit
// TLS, STARTTLS, AUTH PLAIN and LOGIN, and scripted temporary failures.
type fakeSMTP struct {
	t          *testing.T
	listener   net.Listener
	tls        *tls.Config
	roots      *x509.CertPool
	implicit   bool
	starttls   bool
	username   string
	password   string
	echoAuth   bool         // reply to a failed AUTH with the submitted value
	failMail   atomic.Int32 // MAIL commands to answer with 451
	mu         sync.Mutex
	messages   []fakeMessage
	transcript strings.Builder
}

type fakeMessage struct {
	From string
	To   []string
	Data string
	TLS  bool
	User string
}

func newFakeSMTP(t *testing.T, configure func(*fakeSMTP)) *fakeSMTP {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	requireOK(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fake smtp"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, DNSNames: []string{"localhost"},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	requireOK(t, err)
	cert, err := x509.ParseCertificate(der)
	requireOK(t, err)
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	requireOK(t, err)
	server := &fakeSMTP{t: t, listener: listener, roots: roots,
		tls: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}}
	if configure != nil {
		configure(server)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go server.serve()
	return server
}

func (s *fakeSMTP) port() int { return s.listener.Addr().(*net.TCPAddr).Port }

func (s *fakeSMTP) received() []fakeMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]fakeMessage(nil), s.messages...)
}

func (s *fakeSMTP) log() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.transcript.String()
}

func (s *fakeSMTP) serve() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		go s.session(conn)
	}
}

func (s *fakeSMTP) record(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.transcript.WriteString(line + "\n")
}

func (s *fakeSMTP) session(raw net.Conn) {
	defer raw.Close()
	_ = raw.SetDeadline(time.Now().Add(10 * time.Second))
	conn := raw
	secure := false
	if s.implicit {
		server := tls.Server(raw, s.tls)
		if server.Handshake() != nil {
			return
		}
		conn, secure = server, true
	}
	text := textproto.NewConn(conn)
	reply := func(code int, message string) { _ = text.PrintfLine("%d %s", code, message) }
	reply(220, "fake ESMTP")
	var message fakeMessage
	authed := ""
	for {
		line, err := text.ReadLine()
		if err != nil {
			return
		}
		s.record(line)
		verb, arg, _ := strings.Cut(line, " ")
		switch strings.ToUpper(verb) {
		case "EHLO":
			lines := []string{"fake"}
			if s.starttls && !secure {
				lines = append(lines, "STARTTLS")
			}
			if s.username != "" {
				lines = append(lines, "AUTH PLAIN LOGIN")
			}
			lines = append(lines, "8BITMIME")
			for i, item := range lines {
				separator := "-"
				if i == len(lines)-1 {
					separator = " "
				}
				_ = text.PrintfLine("250%s%s", separator, item)
			}
		case "HELO", "NOOP", "RSET":
			reply(250, "ok")
		case "STARTTLS":
			if !s.starttls || secure {
				reply(502, "not supported")
				continue
			}
			reply(220, "go ahead")
			server := tls.Server(raw, s.tls)
			if server.Handshake() != nil {
				return
			}
			conn, secure = server, true
			text = textproto.NewConn(conn)
		case "AUTH":
			mechanism, initial, _ := strings.Cut(arg, " ")
			var user, password string
			switch strings.ToUpper(mechanism) {
			case "PLAIN":
				if initial == "" {
					reply(334, "")
					initial, _ = text.ReadLine()
				}
				decoded, _ := base64.StdEncoding.DecodeString(initial)
				parts := strings.Split(string(decoded), "\x00")
				if len(parts) == 3 {
					user, password = parts[1], parts[2]
				}
			case "LOGIN":
				reply(334, base64.StdEncoding.EncodeToString([]byte("Username:")))
				encoded, _ := text.ReadLine()
				decoded, _ := base64.StdEncoding.DecodeString(encoded)
				user = string(decoded)
				reply(334, base64.StdEncoding.EncodeToString([]byte("Password:")))
				encoded, _ = text.ReadLine()
				decoded, _ = base64.StdEncoding.DecodeString(encoded)
				password = string(decoded)
			}
			if user == s.username && password == s.password && s.username != "" {
				authed = user
				reply(235, "authenticated")
			} else if s.echoAuth {
				reply(535, "authentication failed for "+user+" with "+password)
			} else {
				reply(535, "authentication failed")
			}
		case "MAIL":
			if s.username != "" && authed == "" {
				reply(530, "authentication required")
				continue
			}
			if s.failMail.Load() > 0 {
				s.failMail.Add(-1)
				reply(451, "try again later")
				continue
			}
			message = fakeMessage{From: angle(arg), TLS: secure, User: authed}
			reply(250, "ok")
		case "RCPT":
			message.To = append(message.To, angle(arg))
			reply(250, "ok")
		case "DATA":
			reply(354, "send data")
			data, err := text.ReadDotBytes()
			if err != nil {
				return
			}
			message.Data = string(data)
			s.mu.Lock()
			s.messages = append(s.messages, message)
			s.mu.Unlock()
			reply(250, "queued")
		case "QUIT":
			reply(221, "bye")
			return
		default:
			reply(502, "unknown command")
		}
	}
}

// readMessage splits a received message into headers and body.
func readMessage(t *testing.T, data string) (textproto.MIMEHeader, string) {
	t.Helper()
	reader := textproto.NewReader(bufio.NewReader(strings.NewReader(data)))
	header, err := reader.ReadMIMEHeader()
	requireOK(t, err)
	_, body, _ := strings.Cut(data, "\n\n")
	return header, body
}

func angle(arg string) string {
	_, rest, _ := strings.Cut(arg, "<")
	address, _, _ := strings.Cut(rest, ">")
	return address
}
