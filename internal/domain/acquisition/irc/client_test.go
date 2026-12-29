package irc

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/irc/ircfake"
)

type testCert struct {
	server *tls.Config
	roots  *x509.CertPool
	leaf   *x509.Certificate
}

func newTestCert(t *testing.T) testCert {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fake irc"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	return testCert{
		server: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}},
		roots:  roots, leaf: leaf,
	}
}

// recorder collects handler callbacks.
type recorder struct {
	mu       sync.Mutex
	states   []Status
	messages []ChannelMessage
	changed  chan struct{}
}

func newRecorder() *recorder { return &recorder{changed: make(chan struct{}, 1)} }

func (r *recorder) handler() Handler {
	return Handler{
		State: func(s Status) {
			r.mu.Lock()
			r.states = append(r.states, s)
			r.mu.Unlock()
			r.poke()
		},
		Message: func(m ChannelMessage) {
			r.mu.Lock()
			r.messages = append(r.messages, m)
			r.mu.Unlock()
			r.poke()
		},
	}
}

func (r *recorder) poke() {
	select {
	case r.changed <- struct{}{}:
	default:
	}
}

func (r *recorder) waitFor(t *testing.T, what string, ok func(states []Status, messages []ChannelMessage) bool) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		r.mu.Lock()
		done := ok(r.states, r.messages)
		r.mu.Unlock()
		if done {
			return
		}
		select {
		case <-r.changed:
		case <-deadline:
			r.mu.Lock()
			defer r.mu.Unlock()
			t.Fatalf("timed out waiting for %s; states=%+v", what, r.states)
		}
	}
}

func lastState(states []Status) Status {
	if len(states) == 0 {
		return Status{}
	}
	return states[len(states)-1]
}

func joined(channel string) func([]Status, []ChannelMessage) bool {
	return func(states []Status, _ []ChannelMessage) bool {
		s := lastState(states)
		return s.State == StateConnected && s.Channels[channel] == ChannelJoined
	}
}

func fastBackoff() Backoff {
	return Backoff{Min: 20 * time.Millisecond, Max: 200 * time.Millisecond, Stable: time.Hour}
}

func TestClientTLSWithSASLAndInvite(t *testing.T) {
	cert := newTestCert(t)
	srv, err := ircfake.Start(ircfake.Options{TLS: cert.server, SASLAccount: "acct", SASLPassword: "pw",
		InviteBot: "Gatekeeper", InviteMessage: "invite me KEY", InviteOnly: []string{"#announce"}, Taken: []string{"bot"}})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	host, port := srv.Addr()
	rec := newRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := Config{Server: host, Port: port, TLS: true, RootCAs: cert.roots, TLSPin: SPKIPin(cert.leaf),
		Nick: "bot", Auth: AuthSASL, Account: "acct", Password: "pw", InviteCommand: "Gatekeeper invite me KEY",
		Channels: []ChannelConfig{{Name: "#announce"}}, Backoff: fastBackoff()}
	done := make(chan struct{})
	go func() { Run(ctx, cfg, rec.handler()); close(done) }()
	rec.waitFor(t, "join after invite", joined("#announce"))
	if s := lastState(rec.states); s.Nick != "bot_" {
		t.Fatalf("nick %q; want the fallback after 433", s.Nick)
	}
	srv.Say("#announce", "Announcer", "hello \x02world\x02")
	rec.waitFor(t, "message", func(_ []Status, m []ChannelMessage) bool {
		return len(m) == 1 && m[0].Nick == "Announcer" && m[0].Channel == "#announce" && m[0].Text == "hello \x02world\x02"
	})

	// Reconnect after the server drops the connection.
	srv.DropAll()
	rec.waitFor(t, "disconnect", func(states []Status, _ []ChannelMessage) bool {
		for _, s := range states {
			if s.State == StateDisconnected {
				return true
			}
		}
		return false
	})
	rec.waitFor(t, "rejoin", joined("#announce"))
	if srv.Accepts() < 2 {
		t.Fatalf("accepts = %d", srv.Accepts())
	}
	// A kick is answered with a rejoin.
	srv.Kick("#announce")
	if !srv.WaitJoined("#announce", 5*time.Second) {
		t.Fatal("no rejoin after kick")
	}
	cancel()
	<-done
	if s := lastState(rec.states); s.State != StateStopped {
		t.Fatalf("final state %s", s.State)
	}
}

func TestClientNickServAndChannelKey(t *testing.T) {
	srv, err := ircfake.Start(ircfake.Options{NickServAccount: "acct", NickServPassword: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	host, port := srv.Addr()
	rec := newRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Run(ctx, Config{Server: host, Port: port, Nick: "bot", Pass: "serverpass", Auth: AuthNickServ, Account: "acct", Password: "pw",
		Channels: []ChannelConfig{{Name: "#chan", Key: "chankey"}}, Backoff: fastBackoff()}, rec.handler())
	rec.waitFor(t, "join", joined("#chan"))
	for _, want := range []string{"PASS serverpass", "PRIVMSG NickServ :IDENTIFY acct pw", "JOIN #chan chankey"} {
		if !srv.WaitFor(want, time.Second) {
			t.Errorf("server never received %q", want)
		}
	}
	seenIdentifying := false
	for _, s := range rec.states {
		seenIdentifying = seenIdentifying || s.State == StateIdentifying
	}
	if !seenIdentifying {
		t.Error("no identifying state")
	}
}

func TestClientAuthFailures(t *testing.T) {
	for name, cfg := range map[string]Config{
		"sasl":     {Nick: "bot", Auth: AuthSASL, Account: "acct", Password: "wrong"},
		"nickserv": {Nick: "bot", Auth: AuthNickServ, Account: "acct", Password: "wrong"},
	} {
		t.Run(name, func(t *testing.T) {
			srv, err := ircfake.Start(ircfake.Options{SASLAccount: "acct", SASLPassword: "pw", NickServAccount: "acct", NickServPassword: "pw"})
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close()
			cfg.Server, cfg.Port = srv.Addr()
			cfg.Backoff = Backoff{Min: 10 * time.Millisecond, Max: time.Hour, Stable: time.Hour}
			rec := newRecorder()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go Run(ctx, cfg, rec.handler())
			rec.waitFor(t, "auth failure", func(states []Status, _ []ChannelMessage) bool {
				return lastState(states).State == StateAuthFailed
			})
			time.Sleep(100 * time.Millisecond)
			if srv.Accepts() != 1 {
				t.Fatalf("reconnected %d times after an auth failure", srv.Accepts()-1)
			}
		})
	}
}

func TestClientRejectsWrongPin(t *testing.T) {
	cert := newTestCert(t)
	other := newTestCert(t)
	srv, err := ircfake.Start(ircfake.Options{TLS: cert.server})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	host, port := srv.Addr()
	rec := newRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Run(ctx, Config{Server: host, Port: port, TLS: true, RootCAs: cert.roots, TLSPin: SPKIPin(other.leaf), Nick: "bot",
		Backoff: fastBackoff()}, rec.handler())
	rec.waitFor(t, "pin failure", func(states []Status, _ []ChannelMessage) bool {
		s := lastState(states)
		return s.State == StateDisconnected && s.Error != ""
	})
	// Unknown CA: verification is never disabled.
	rec2 := newRecorder()
	go Run(ctx, Config{Server: host, Port: port, TLS: true, Nick: "bot", Backoff: fastBackoff()}, rec2.handler())
	rec2.waitFor(t, "untrusted certificate", func(states []Status, _ []ChannelMessage) bool {
		s := lastState(states)
		return s.State == StateDisconnected && s.Error != ""
	})
	if !PinMatches("sha256/"+SPKIPin(cert.leaf), cert.leaf) || PinMatches("00", cert.leaf) {
		t.Fatal("PinMatches")
	}
}
