package lan

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSelfSignedCertificateIsStable(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	first, err := LoadOrCreateSelfSigned(dir, []string{"host.local"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := first.PrivateKey.(interface{ Public() any }); !ok && first.PrivateKey == nil {
		t.Fatal("no private key")
	}
	if first.Leaf.PublicKeyAlgorithm != x509.ECDSA || first.Leaf.DNSNames[len(first.Leaf.DNSNames)-1] != "host.local" {
		t.Fatalf("certificate = %v %v", first.Leaf.PublicKeyAlgorithm, first.Leaf.DNSNames)
	}
	second, err := LoadOrCreateSelfSigned(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if Fingerprint(first.Leaf) != Fingerprint(second.Leaf) || len(Fingerprint(first.Leaf)) != 64 {
		t.Fatal("fingerprint changed on reload")
	}
	if runtime.GOOS != "windows" {
		for _, name := range []string{selfSignedCert, selfSignedKey} {
			info, err := os.Stat(filepath.Join(dir, name))
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("%s mode = %v, %v", name, info.Mode(), err)
			}
		}
	}
}

func TestFileCertificateReloads(t *testing.T) {
	dir := t.TempDir()
	write := func(sub string) string {
		cert, err := LoadOrCreateSelfSigned(filepath.Join(dir, sub), nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{selfSignedCert, selfSignedKey} {
			raw, _ := os.ReadFile(filepath.Join(dir, sub, name))
			if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return Fingerprint(cert.Leaf)
	}
	one := write("a")
	files, err := newFileCertificate(filepath.Join(dir, selfSignedCert), filepath.Join(dir, selfSignedKey))
	if err != nil {
		t.Fatal(err)
	}
	files.every = 0
	got := func() string {
		c, _ := files.get(nil)
		leaf, _ := x509.ParseCertificate(c.Certificate[0])
		return Fingerprint(leaf)
	}
	if got() != one {
		t.Fatal("first pair not served")
	}
	time.Sleep(10 * time.Millisecond)
	two := write("b")
	if got() != two {
		t.Fatal("changed pair not reloaded")
	}
}

func TestGuardRejectsRebindingHosts(t *testing.T) {
	m := &Manager{cfg: Config{LoopbackURL: "http://127.0.0.1:7979", Hostname: func() (string, error) { return "Desk_Top.lan", nil }}}
	m.names = m.hostNames()
	h := m.guard(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	cases := []struct {
		host, origin string
		want         int
	}{
		{"127.0.0.1:7979", "", 204},
		{"[::1]:7979", "", 204},
		{"192.168.1.20:7979", "https://192.168.1.20:7979", 204},
		{"localhost:7979", "http://localhost:7979", 204},
		{"desk_top.lan:7979", "", 204},
		{"desk-top.local:7979", "", 204},
		{"bonnyread-desk-top.local:7979", "", 204},
		{"DESK-TOP.LOCAL.:7979", "", 204},
		{"evil.example:7979", "", 421},
		{"127.0.0.1:7979", "http://evil.example:7979", 403},
		{"127.0.0.1:7979", "null", 403},
	}
	for _, tc := range cases {
		r := httptest.NewRequest("GET", "/api/v1/meta", nil)
		r.Host = tc.host
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("Host %q Origin %q = %d, want %d", tc.host, tc.origin, w.Code, tc.want)
		}
		if w.Code == 421 && !strings.Contains(w.Body.String(), `"code":"host_not_allowed"`) {
			t.Errorf("body = %s", w.Body)
		}
	}
}

type fakeAdvert struct {
	mu     sync.Mutex
	adv    []Advert
	closed int
}

func (f *fakeAdvert) start(a Advert) (Advertisement, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.adv = append(f.adv, a)
	return f, nil
}

func (f *fakeAdvert) Shutdown() { f.mu.Lock(); f.closed++; f.mu.Unlock() }

func freePort(t *testing.T) int {
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func pinnedClient(fingerprint string) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true, // the pin below replaces WebPKI, as API-082 does
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			leaf, err := x509.ParseCertificate(raw[0])
			if err != nil || Fingerprint(leaf) != fingerprint {
				return errors.New("pin mismatch")
			}
			return nil
		},
	}}}
}

func get(t *testing.T, client *http.Client, url string) int {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

func TestManagerSwitchesLANAccess(t *testing.T) {
	port := freePort(t)
	data := t.TempDir()
	ads := &fakeAdvert{}
	cfg := Config{
		Address: "127.0.0.1:" + strconv.Itoa(port), DataDir: data, Toggleable: true,
		LoopbackURL: "http://127.0.0.1:" + strconv.Itoa(port), ServerID: "srv-1", APIVersion: "1.2.0",
		Handler:   http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }),
		Advertise: ads.start, Hostname: func() (string, error) { return "desk", nil },
		Addresses: func() []string { return []string{"192.0.2.10"} },
	}
	m, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	loopback := "http://127.0.0.1:" + strconv.Itoa(port) + "/"
	if code := get(t, http.DefaultClient, loopback); code != 204 {
		t.Fatalf("loopback = %d", code)
	}
	if s := m.Status(); s.Enabled || s.Fingerprint != "" || len(s.URLs) != 1 {
		t.Fatalf("status before = %+v", s)
	}

	s, err := m.SetLAN(true)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Enabled || !s.Advertising || len(s.Fingerprint) != 64 {
		t.Fatalf("status = %+v", s)
	}
	wantURLs := []string{cfg.LoopbackURL, "https://192.0.2.10:" + strconv.Itoa(port), "https://desk.local:" + strconv.Itoa(port)}
	if strings.Join(s.URLs, " ") != strings.Join(wantURLs, " ") {
		t.Fatalf("urls = %v", s.URLs)
	}
	if !strings.HasPrefix(m.Address(), "0.0.0.0:") {
		t.Fatalf("address = %s", m.Address())
	}
	ad := ads.adv[0]
	if ad.Host != "bonnyread-desk" || ad.Port != port || !strings.Contains(strings.Join(ad.TXT, " "), "id=srv-1 path=/ tls=1 v=1.2.0 fp="+s.Fingerprint) {
		t.Fatalf("advert = %+v", ad)
	}
	// Plain HTTP still works from loopback; TLS works with the pin.
	if code := get(t, http.DefaultClient, loopback); code != 204 {
		t.Fatalf("plain loopback after enable = %d", code)
	}
	if code := get(t, pinnedClient(s.Fingerprint), "https://127.0.0.1:"+strconv.Itoa(port)+"/"); code != 204 {
		t.Fatalf("pinned TLS = %d", code)
	}
	if _, err := pinnedClient(strings.Repeat("0", 64)).Get("https://127.0.0.1:" + strconv.Itoa(port) + "/"); err == nil {
		t.Fatal("wrong pin accepted")
	}
	if _, err := os.Stat(filepath.Join(data, stateFile)); err != nil {
		t.Fatal("state not saved")
	}

	// A restart keeps LAN access on.
	m.Close()
	m2, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := m2.Start(); err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	if s2 := m2.Status(); !s2.Enabled || s2.Fingerprint != s.Fingerprint {
		t.Fatalf("after restart = %+v", s2)
	}
	off, err := m2.SetLAN(false)
	if err != nil || off.Enabled || off.Advertising || off.Fingerprint != "" || len(off.URLs) != 1 {
		t.Fatalf("disable = %+v, %v", off, err)
	}
	if !strings.HasPrefix(m2.Address(), "127.0.0.1:") {
		t.Fatalf("address after disable = %s", m2.Address())
	}
	if _, err := os.Stat(filepath.Join(data, stateFile)); !os.IsNotExist(err) {
		t.Fatal("state not removed")
	}
	if code := get(t, http.DefaultClient, loopback); code != 204 {
		t.Fatalf("loopback after disable = %d", code)
	}
}

func TestManagerRefusesWhenNotToggleable(t *testing.T) {
	m, err := New(Config{Address: "0.0.0.0:7979", DataDir: t.TempDir(), LoopbackURL: "https://media.example"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetLAN(true); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if _, err := New(Config{Address: "127.0.0.1:7979", TLSMode: "bogus"}); err == nil {
		t.Fatal("bad TLS mode accepted")
	}
}

func TestManagerKeepsLoopbackWhenWildcardBusy(t *testing.T) {
	port := freePort(t)
	busy, err := net.Listen("tcp", "0.0.0.0:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	m, err := New(Config{Address: "127.0.0.1:" + strconv.Itoa(port), DataDir: t.TempDir(), Toggleable: true,
		Handler: http.NotFoundHandler(), Advertise: (&fakeAdvert{}).start, Addresses: func() []string { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Start(); err != nil {
		t.Skipf("loopback and wildcard cannot share a port here: %v", err)
	}
	defer m.Close()
	if _, err := m.SetLAN(true); !errors.Is(err, ErrBind) {
		t.Fatalf("err = %v", err)
	}
	if m.Enabled() || !strings.HasPrefix(m.Address(), "127.0.0.1:") {
		t.Fatalf("state after failed bind: %v %s", m.Enabled(), m.Address())
	}
}
