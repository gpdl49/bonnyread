package lan

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// stateFile records whether LAN access is on, in the data directory, so the
// choice survives restarts. The bind address is node-local configuration.
const stateFile = "lan-access.json"

// shutdownGrace is how long connections of a replaced listener may finish,
// such as the response to the request that switched LAN access.
const shutdownGrace = 3 * time.Second

var (
	// ErrUnavailable: the listener is set by the deployment, not here.
	ErrUnavailable = errors.New("LAN access is configured by this server's deployment")
	// ErrBind: the new listener could not be opened; the old one is back.
	ErrBind = errors.New("could not open the listener")
)

// Config describes the main listener.
type Config struct {
	// Address is the configured listen address (BONNYREAD_HTTP_ADDR).
	Address string
	Handler http.Handler
	// DataDir holds tls/ and the LAN access state.
	DataDir string
	// TLSMode is off (or empty), self-signed or files (DEP-013).
	TLSMode           string
	CertFile, KeyFile string
	// Toggleable is the desktop topology: a loopback listener whose LAN
	// access the Owner may switch (DEP-003). It also turns on the
	// DNS-rebinding guard.
	Toggleable bool
	// LoopbackURL is the public origin plus base path, the first URL.
	LoopbackURL string
	BasePath    string
	ServerID    string
	APIVersion  string
	// Advertise defaults to the zeroconf responder.
	Advertise AdvertiseFunc
	// Hostname defaults to os.Hostname; Addresses to the up interfaces'
	// IPv4 addresses. Tests replace them.
	Hostname  func() (string, error)
	Addresses func() []string
	Logger    *slog.Logger

	ReadHeaderTimeout, ReadTimeout, IdleTimeout time.Duration
}

// Status is the state reported by GET /api/v1/system/lan-access.
type Status struct {
	Available      bool
	Enabled        bool
	Port           int
	URLs           []string
	Fingerprint    string
	Advertising    bool
	AdvertiseError string
}

// Manager owns the main listener and swaps it when LAN access changes.
type Manager struct {
	cfg     Config
	port    int
	label   string   // sanitised first label of the host name
	names   []string // host names the guard accepts
	handler http.Handler
	errs    chan error
	files   *fileCertificate

	mu      sync.Mutex
	enabled bool
	current *binding
	cert    *tls.Certificate
	ad      Advertisement
	adErr   string
	closed  bool
}

type binding struct {
	raw      net.Listener
	split    *split
	servers  []*http.Server
	stopping atomic.Bool
}

// New prepares the listener without binding it.
func New(cfg Config) (*Manager, error) {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Advertise == nil {
		cfg.Advertise = Advertise
	}
	if cfg.Hostname == nil {
		cfg.Hostname = os.Hostname
	}
	if cfg.Addresses == nil {
		cfg.Addresses = interfaceAddresses
	}
	_, portText, err := net.SplitHostPort(cfg.Address)
	if err != nil {
		return nil, fmt.Errorf("listen address: %w", err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return nil, errors.New("listen address needs a port from 1 to 65535")
	}
	m := &Manager{cfg: cfg, port: port, errs: make(chan error, 4)}
	switch cfg.TLSMode {
	case "", TLSOff:
	case TLSSelfSigned:
		if err := m.ensureSelfSigned(); err != nil {
			return nil, err
		}
	case TLSFiles:
		if cfg.CertFile == "" || cfg.KeyFile == "" {
			return nil, errors.New("BONNYREAD_TLS_MODE=files needs BONNYREAD_TLS_CERT_FILE and BONNYREAD_TLS_KEY_FILE")
		}
		if m.files, err = newFileCertificate(cfg.CertFile, cfg.KeyFile); err != nil {
			return nil, fmt.Errorf("BONNYREAD_TLS_CERT_FILE at %q or BONNYREAD_TLS_KEY_FILE at %q: %w", cfg.CertFile, cfg.KeyFile, err)
		}
	default:
		return nil, errors.New("BONNYREAD_TLS_MODE must be off, self-signed or files")
	}
	m.names = m.hostNames()
	m.handler = cfg.Handler
	if cfg.Toggleable {
		m.handler = m.guard(cfg.Handler)
		if m.enabled, err = m.loadState(); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func (m *Manager) hostNames() []string {
	names := []string{"localhost"}
	if u, err := url.Parse(m.cfg.LoopbackURL); err == nil && u.Hostname() != "" {
		names = append(names, strings.ToLower(u.Hostname()))
	}
	if host, err := m.cfg.Hostname(); err == nil && host != "" {
		host = strings.ToLower(strings.TrimSuffix(host, "."))
		m.label = sanitiseLabel(strings.SplitN(host, ".", 2)[0])
		names = append(names, host, host+".local", m.label, m.label+".local", "bonnyread-"+m.label+".local")
	}
	return names
}

func sanitiseLabel(label string) string {
	out := []byte(label)
	for i, c := range out {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			out[i] = '-'
		}
	}
	if len(out) == 0 {
		return "host"
	}
	return string(out)
}

// Handler is the guarded handler the listener serves.
func (m *Manager) Handler() http.Handler { return m.handler }

// Errors reports a listener that stopped on its own.
func (m *Manager) Errors() <-chan error { return m.errs }

// Start binds the listener. When the saved state asks for LAN access and
// the wildcard address cannot be bound, the loopback listener is used and
// the error is logged; the state is kept so the next start tries again.
func (m *Manager) Start() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.enabled {
		if err := m.ensureSelfSigned(); err != nil {
			return err
		}
		b, err := m.bind(true)
		if err == nil {
			m.current = b
			m.updateAdvertisement()
			return nil
		}
		m.cfg.Logger.Error("Could not open the LAN listener; serving loopback only", "error", err)
		m.enabled = false
	}
	b, err := m.bind(false)
	if err != nil {
		return err
	}
	m.current = b
	return nil
}

// Address is the bound listener address.
func (m *Manager) Address() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.current == nil {
		return ""
	}
	return m.current.raw.Addr().String()
}

func (m *Manager) tlsOn(lan bool) bool {
	return lan || m.cfg.TLSMode == TLSSelfSigned || m.cfg.TLSMode == TLSFiles
}

func (m *Manager) bind(lan bool) (*binding, error) {
	network, address := "tcp", m.cfg.Address
	if lan {
		network, address = "tcp4", net.JoinHostPort("0.0.0.0", strconv.Itoa(m.port))
	}
	raw, err := net.Listen(network, address)
	if err != nil {
		return nil, err
	}
	b := &binding{raw: raw}
	if !m.tlsOn(lan) {
		srv := m.server()
		b.servers = []*http.Server{srv}
		go m.serve(b, func() error { return srv.Serve(raw) })
		return b, nil
	}
	b.split = newSplit(raw)
	plain, secure := m.server(), m.server()
	secure.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: m.certificate}
	b.servers = []*http.Server{plain, secure}
	go m.serve(b, func() error { return plain.Serve(b.split.plain) })
	go m.serve(b, func() error { return secure.ServeTLS(b.split.tls, "", "") })
	return b, nil
}

func (m *Manager) server() *http.Server {
	return &http.Server{
		Handler: m.handler, ReadHeaderTimeout: m.cfg.ReadHeaderTimeout, ReadTimeout: m.cfg.ReadTimeout,
		IdleTimeout: m.cfg.IdleTimeout, ErrorLog: slog.NewLogLogger(m.cfg.Logger.Handler(), slog.LevelError),
	}
}

func (m *Manager) serve(b *binding, serve func() error) {
	err := serve()
	if b.stopping.Load() || errors.Is(err, http.ErrServerClosed) {
		return
	}
	select {
	case m.errs <- err:
	default:
	}
}

func (b *binding) closeListener() {
	b.stopping.Store(true)
	if b.split != nil {
		b.split.close()
	} else {
		b.raw.Close()
	}
}

func (b *binding) shutdown(grace time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	var wg sync.WaitGroup
	for _, srv := range b.servers {
		wg.Go(func() {
			if srv.Shutdown(ctx) != nil {
				srv.Close() // event streams never go idle
			}
		})
	}
	wg.Wait()
}

func (m *Manager) certificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if m.files != nil {
		return m.files.get(hello)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cert == nil {
		return nil, errors.New("no certificate")
	}
	return m.cert, nil
}

func (m *Manager) ensureSelfSigned() error {
	if m.cert != nil {
		return nil
	}
	var hosts []string
	if host, err := m.cfg.Hostname(); err == nil && host != "" {
		label := sanitiseLabel(strings.SplitN(strings.ToLower(host), ".", 2)[0])
		hosts = append(hosts, strings.ToLower(host), label+".local", "bonnyread-"+label+".local")
	}
	cert, err := LoadOrCreateSelfSigned(filepath.Join(m.cfg.DataDir, "tls"), hosts)
	if err != nil {
		return fmt.Errorf("self-signed certificate: %w", err)
	}
	m.cert = &cert
	return nil
}

// SetLAN turns LAN access on or off (DEP-003). The listener is swapped
// before it returns; the old listener's connections get shutdownGrace to
// finish, which lets the calling request's response through.
func (m *Manager) SetLAN(enabled bool) (Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.cfg.Toggleable {
		return m.statusLocked(), ErrUnavailable
	}
	if m.closed || m.current == nil {
		return m.statusLocked(), errors.New("the listener is not running")
	}
	if enabled == m.enabled {
		return m.statusLocked(), nil
	}
	if enabled {
		if err := m.ensureSelfSigned(); err != nil {
			return m.statusLocked(), err
		}
	}
	if err := m.saveState(enabled); err != nil {
		return m.statusLocked(), err
	}
	old := m.current
	old.closeListener()
	next, err := m.bind(enabled)
	if err != nil {
		bindErr := fmt.Errorf("%w: %v", ErrBind, err)
		back, backErr := m.bind(m.enabled)
		saveErr := m.saveState(m.enabled)
		if backErr != nil {
			m.current = nil
			select {
			case m.errs <- fmt.Errorf("reopen listener: %w", backErr):
			default:
			}
		} else {
			m.current = back
		}
		go old.shutdown(shutdownGrace)
		return m.statusLocked(), errors.Join(bindErr, saveErr)
	}
	m.current, m.enabled = next, enabled
	go old.shutdown(shutdownGrace)
	m.updateAdvertisement()
	m.cfg.Logger.Info("LAN access changed", "enabled", enabled, "address", next.raw.Addr().String())
	return m.statusLocked(), nil
}

func (m *Manager) updateAdvertisement() {
	if !m.enabled {
		if m.ad != nil {
			m.ad.Shutdown()
		}
		m.ad, m.adErr = nil, ""
		return
	}
	if m.ad != nil {
		return
	}
	txt := []string{"id=" + m.cfg.ServerID, "path=" + basePath(m.cfg.BasePath), "tls=1", "v=" + m.cfg.APIVersion}
	if m.cert != nil {
		txt = append(txt, "fp="+Fingerprint(m.cert.Leaf))
	}
	ad, err := m.cfg.Advertise(Advert{
		Instance: "Bonnyread on " + m.label, Host: "bonnyread-" + m.label, Port: m.port,
		IPs: m.cfg.Addresses(), TXT: txt,
	})
	if err != nil {
		m.adErr = err.Error()
		m.cfg.Logger.Warn("Could not start the mDNS advertisement", "error", err)
		return
	}
	m.ad, m.adErr = ad, ""
}

func basePath(base string) string {
	if base == "" {
		return "/"
	}
	return base
}

// Enabled reports whether LAN access is on.
func (m *Manager) Enabled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.enabled
}

// Status reports the listener state.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statusLocked()
}

func (m *Manager) statusLocked() Status {
	s := Status{Available: m.cfg.Toggleable, Enabled: m.enabled, Port: m.port, URLs: []string{m.cfg.LoopbackURL},
		Advertising: m.ad != nil, AdvertiseError: m.adErr}
	if m.cert != nil && (m.enabled || m.cfg.TLSMode == TLSSelfSigned) {
		s.Fingerprint = Fingerprint(m.cert.Leaf)
	}
	if m.enabled {
		suffix := ":" + strconv.Itoa(m.port) + m.cfg.BasePath
		for _, ip := range m.cfg.Addresses() {
			s.URLs = append(s.URLs, "https://"+ip+suffix)
		}
		if m.label != "" {
			s.URLs = append(s.URLs, "https://"+m.label+".local"+suffix)
		}
	}
	return s
}

// Close stops the advertisement and the listener.
func (m *Manager) Close() error {
	m.mu.Lock()
	m.closed = true
	if m.ad != nil {
		m.ad.Shutdown()
		m.ad = nil
	}
	current := m.current
	m.current = nil
	m.mu.Unlock()
	if current != nil {
		current.closeListener()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		for _, srv := range current.servers {
			_ = srv.Shutdown(ctx)
			_ = srv.Close()
		}
	}
	return nil
}

type savedState struct {
	Enabled bool `json:"enabled"`
}

func (m *Manager) loadState() (bool, error) {
	raw, err := os.ReadFile(filepath.Join(m.cfg.DataDir, stateFile))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var state savedState
	if err := json.Unmarshal(raw, &state); err != nil {
		return false, fmt.Errorf("%s: %w", stateFile, err)
	}
	return state.Enabled, nil
}

func (m *Manager) saveState(enabled bool) error {
	if !enabled {
		err := os.Remove(filepath.Join(m.cfg.DataDir, stateFile))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	raw, _ := json.Marshal(savedState{Enabled: true})
	if err := os.MkdirAll(m.cfg.DataDir, 0o700); err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(m.cfg.DataDir, stateFile), raw)
}

// interfaceAddresses lists the IPv4 addresses of up, non-loopback
// interfaces that other devices on the network can reach.
func interfaceAddresses() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipnet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			if ip := ipnet.IP.To4(); ip != nil && ip.IsGlobalUnicast() {
				out = append(out, ip.String())
			}
		}
	}
	return out
}
