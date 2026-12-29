package irc

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// AuthMechanism is the network's authentication.
type AuthMechanism string

const (
	AuthNone     AuthMechanism = ""
	AuthSASL     AuthMechanism = "sasl"     // SASL PLAIN during registration
	AuthNickServ AuthMechanism = "nickserv" // IDENTIFY after registration
)

// ChannelConfig is one channel to join.
type ChannelConfig struct {
	Name string
	Key  string
}

// Backoff controls reconnect delays. The delay doubles after each failed or
// short-lived connection, from Min up to Max; a connection that stayed up
// for Stable resets it (flapping handling).
type Backoff struct {
	Min, Max, Stable time.Duration
}

// Config describes one IRC network connection (03-acquisition §18
// IrcNetwork).
type Config struct {
	Server string
	Port   int
	TLS    bool
	// TLSPin optionally pins the server's leaf SPKI SHA-256 (hex or
	// base64). Certificate verification is never disabled (ARC-068).
	TLSPin  string
	RootCAs *x509.CertPool // nil uses the system roots

	Pass          string
	Nick          string
	Auth          AuthMechanism
	Account       string
	Password      string
	InviteCommand string // "<bot> <message>", sent as a PRIVMSG after identifying
	Channels      []ChannelConfig

	// Dial opens the TCP connection, through the network's egress proxy
	// when one is configured. Nil uses a direct dialer.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)

	Backoff         Backoff
	RegisterTimeout time.Duration // default 60s
	IdentifyWait    time.Duration // default 10s
	PingInterval    time.Duration // idle time before a client PING; default 2m
	PingTimeout     time.Duration // default 60s
}

// State is the network state (ACQ-139).
type State string

const (
	StateConnecting   State = "connecting"
	StateRegistering  State = "registering"
	StateIdentifying  State = "identifying"
	StateConnected    State = "connected"
	StateDisconnected State = "disconnected"
	StateAuthFailed   State = "auth_failed"
	StateStopped      State = "stopped"
)

// ChannelState is a channel's state.
type ChannelState string

const (
	ChannelJoining       ChannelState = "joining"
	ChannelJoined        ChannelState = "joined"
	ChannelWaitingInvite ChannelState = "waiting_invite"
	ChannelFailed        ChannelState = "failed"
	ChannelParted        ChannelState = "parted"
)

// Status is a snapshot of the connection.
type Status struct {
	State    State                   `json:"state"`
	Nick     string                  `json:"nick,omitempty"`
	Channels map[string]ChannelState `json:"channels"`
	Error    string                  `json:"error,omitempty"`
	Since    time.Time               `json:"since"`
}

// ChannelMessage is one channel message.
type ChannelMessage struct {
	Channel string
	Nick    string
	Text    string
	At      time.Time
}

// Handler receives messages and state changes. Callbacks run on the
// connection's goroutine and must not block for long.
type Handler struct {
	Message func(ChannelMessage)
	State   func(Status)
}

// ErrAuth is returned when the network rejects authentication.
var ErrAuth = errors.New("IRC authentication failed")

func (c Config) withDefaults() Config {
	if c.Backoff.Min <= 0 {
		c.Backoff.Min = 15 * time.Second
	}
	if c.Backoff.Max <= 0 {
		c.Backoff.Max = 10 * time.Minute
	}
	if c.Backoff.Stable <= 0 {
		c.Backoff.Stable = 2 * time.Minute
	}
	if c.RegisterTimeout <= 0 {
		c.RegisterTimeout = time.Minute
	}
	if c.IdentifyWait <= 0 {
		c.IdentifyWait = 10 * time.Second
	}
	if c.PingInterval <= 0 {
		c.PingInterval = 2 * time.Minute
	}
	if c.PingTimeout <= 0 {
		c.PingTimeout = time.Minute
	}
	if c.Port == 0 {
		c.Port = 6667
		if c.TLS {
			c.Port = 6697
		}
	}
	return c
}

// Run keeps the connection up until ctx ends, reconnecting with backoff.
// Authentication failures wait the maximum backoff.
func Run(ctx context.Context, cfg Config, h Handler) {
	cfg = cfg.withDefaults()
	delay := cfg.Backoff.Min
	for ctx.Err() == nil {
		s := newSession(cfg, h)
		started := time.Now()
		err := s.run(ctx)
		if ctx.Err() != nil {
			s.setState(StateStopped, "")
			return
		}
		state := StateDisconnected
		if errors.Is(err, ErrAuth) {
			state, delay = StateAuthFailed, cfg.Backoff.Max
		} else if time.Since(started) >= cfg.Backoff.Stable {
			delay = cfg.Backoff.Min
		}
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		s.setState(state, msg)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			s.setState(StateStopped, "")
			return
		case <-timer.C:
		}
		if state != StateAuthFailed {
			delay = min(delay*2, cfg.Backoff.Max)
		}
	}
}

type session struct {
	cfg Config
	h   Handler

	mu     sync.Mutex
	conn   net.Conn
	status Status

	nick       string
	registered bool
	identified bool
	capDone    bool
}

func newSession(cfg Config, h Handler) *session {
	s := &session{cfg: cfg, h: h, nick: cfg.Nick}
	s.status = Status{State: StateConnecting, Channels: map[string]ChannelState{}, Since: time.Now()}
	return s
}

func (s *session) setState(state State, errText string) {
	s.mu.Lock()
	if s.status.State == state && s.status.Error == errText {
		s.mu.Unlock()
		return
	}
	s.status.State, s.status.Error, s.status.Since, s.status.Nick = state, errText, time.Now(), s.nick
	if state != StateConnected {
		for name := range s.status.Channels {
			if state == StateDisconnected || state == StateStopped || state == StateAuthFailed {
				s.status.Channels[name] = ChannelParted
			}
		}
	}
	snapshot := s.snapshotLocked()
	s.mu.Unlock()
	if s.h.State != nil {
		s.h.State(snapshot)
	}
}

func (s *session) setChannel(name string, state ChannelState) {
	key := s.channelKey(name)
	if key == "" {
		return
	}
	s.mu.Lock()
	if s.status.Channels[key] == state {
		s.mu.Unlock()
		return
	}
	s.status.Channels[key] = state
	snapshot := s.snapshotLocked()
	s.mu.Unlock()
	if s.h.State != nil {
		s.h.State(snapshot)
	}
}

func (s *session) snapshotLocked() Status {
	out := s.status
	out.Channels = make(map[string]ChannelState, len(s.status.Channels))
	for k, v := range s.status.Channels {
		out.Channels[k] = v
	}
	return out
}

// channelKey returns the configured channel name matching name, or "".
func (s *session) channelKey(name string) string {
	for _, c := range s.cfg.Channels {
		if strings.EqualFold(c.Name, name) {
			return c.Name
		}
	}
	return ""
}

func (s *session) dial(ctx context.Context) (net.Conn, error) {
	address := net.JoinHostPort(s.cfg.Server, strconv.Itoa(s.cfg.Port))
	dialCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	dial := s.cfg.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	raw, err := dial(dialCtx, "tcp", address)
	if err != nil {
		return nil, err
	}
	if !s.cfg.TLS {
		return raw, nil
	}
	config := &tls.Config{ServerName: s.cfg.Server, RootCAs: s.cfg.RootCAs, MinVersion: tls.VersionTLS12}
	if pin := s.cfg.TLSPin; pin != "" {
		config.VerifyConnection = func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 || !PinMatches(pin, state.PeerCertificates[0]) {
				return errors.New("IRC server certificate does not match the pinned key")
			}
			return nil
		}
	}
	conn := tls.Client(raw, config)
	if err := conn.HandshakeContext(dialCtx); err != nil {
		raw.Close()
		return nil, err
	}
	return conn, nil
}

// SPKIPin returns the hex SHA-256 of a certificate's public key info.
func SPKIPin(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

// PinMatches compares a configured pin (hex or base64 SHA-256) with a
// certificate.
func PinMatches(pin string, cert *x509.Certificate) bool {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	pin = strings.TrimPrefix(strings.TrimSpace(pin), "sha256/")
	if raw, err := hex.DecodeString(strings.ReplaceAll(pin, ":", "")); err == nil && len(raw) == sha256.Size {
		return string(raw) == string(sum[:])
	}
	if raw, err := base64.StdEncoding.DecodeString(pin); err == nil && len(raw) == sha256.Size {
		return string(raw) == string(sum[:])
	}
	return false
}

func (s *session) send(format string, args ...any) error {
	line := sanitize(fmt.Sprintf(format, args...))
	if len(line) > 510 {
		line = line[:510]
	}
	s.mu.Lock()
	conn := s.conn
	s.mu.Unlock()
	if conn == nil {
		return net.ErrClosed
	}
	_ = conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
	_, err := conn.Write([]byte(line + "\r\n"))
	return err
}

func (s *session) run(ctx context.Context) error {
	s.setState(StateConnecting, "")
	conn, err := s.dial(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.conn = conn
	for _, c := range s.cfg.Channels {
		s.status.Channels[c.Name] = ChannelParted
	}
	s.mu.Unlock()
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	lines := make(chan string, 64)
	readErr := make(chan error, 1)
	go func() {
		reader := bufio.NewReaderSize(conn, 8192)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				readErr <- err
				close(lines)
				return
			}
			lines <- line
		}
	}()

	s.setState(StateRegistering, "")
	if s.cfg.Auth == AuthSASL {
		if err := s.send("CAP LS 302"); err != nil {
			return err
		}
	}
	if s.cfg.Pass != "" {
		if err := s.send("PASS %s", s.cfg.Pass); err != nil {
			return err
		}
	}
	if err := s.send("NICK %s", s.nick); err != nil {
		return err
	}
	if err := s.send("USER %s 0 * :bonnyread", userName(s.nick)); err != nil {
		return err
	}

	register := time.NewTimer(s.cfg.RegisterTimeout)
	defer register.Stop()
	identify := time.NewTimer(time.Hour)
	identify.Stop()
	defer identify.Stop()
	idle := time.NewTimer(s.cfg.PingInterval)
	defer idle.Stop()
	pinged := false

	for {
		select {
		case <-ctx.Done():
			_ = s.send("QUIT :bonnyread stopping")
			return ctx.Err()
		case <-register.C:
			return errors.New("IRC registration timed out")
		case <-identify.C:
			s.afterIdentify()
		case <-idle.C:
			if pinged {
				return errors.New("IRC server stopped responding")
			}
			pinged = true
			_ = s.send("PING :bonnyread")
			idle.Reset(s.cfg.PingTimeout)
		case line, ok := <-lines:
			if !ok {
				err := <-readErr
				return fmt.Errorf("IRC connection closed: %w", err)
			}
			pinged = false
			idle.Reset(s.cfg.PingInterval)
			m, err := ParseMessage(line)
			if err != nil {
				continue
			}
			if err := s.handle(m, register, identify); err != nil {
				return err
			}
		}
	}
}

func userName(nick string) string {
	out := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, nick)
	if out == "" {
		return "bonnyread"
	}
	return out
}

func (s *session) handle(m Message, register, identify *time.Timer) error {
	switch m.Command {
	case "PING":
		return s.send("PONG :%s", m.Trailing())
	case "ERROR":
		return fmt.Errorf("IRC server error: %s", m.Trailing())
	case "CAP":
		return s.handleCAP(m)
	case "AUTHENTICATE":
		if m.Param(0) == "+" {
			payload := s.cfg.Account + "\x00" + s.cfg.Account + "\x00" + s.cfg.Password
			return s.send("AUTHENTICATE %s", base64.StdEncoding.EncodeToString([]byte(payload)))
		}
	case "903": // RPL_SASLSUCCESS
		s.identified = true
		return s.endCAP()
	case "902", "904", "905", "906": // SASL failures
		return ErrAuth
	case "433", "432": // nick in use / erroneous
		if s.registered {
			return nil
		}
		s.nick += "_"
		if len(s.nick) > 30 {
			return errors.New("no usable IRC nick")
		}
		return s.send("NICK %s", s.nick)
	case "001": // RPL_WELCOME
		register.Stop()
		s.registered = true
		if n := m.Param(0); n != "" {
			s.nick = n
		}
		if s.cfg.Auth == AuthNickServ && s.cfg.Password != "" {
			s.setState(StateIdentifying, "")
			account := s.cfg.Account
			if account == "" {
				account = s.cfg.Nick
			}
			identify.Reset(s.cfg.IdentifyWait)
			return s.send("PRIVMSG NickServ :IDENTIFY %s %s", account, s.cfg.Password)
		}
		s.afterIdentify()
	case "900": // RPL_LOGGEDIN
		if s.registered && !s.identified {
			identify.Stop()
			s.afterIdentify()
		}
		s.identified = true
	case "MODE":
		if s.registered && !s.identified && strings.EqualFold(m.Param(0), s.nick) && strings.Contains(m.Param(1), "+") &&
			strings.Contains(m.Param(1), "r") {
			identify.Stop()
			s.afterIdentify()
		}
	case "NOTICE":
		if strings.EqualFold(m.Nick(), "NickServ") && s.registered && !s.identified {
			text := strings.ToLower(m.Trailing())
			switch {
			case strings.Contains(text, "password incorrect"), strings.Contains(text, "invalid password"):
				return ErrAuth
			case strings.Contains(text, "you are now identified"), strings.Contains(text, "now logged in"),
				strings.Contains(text, "password accepted"), strings.Contains(text, "you are now recognized"):
				identify.Stop()
				s.afterIdentify()
			}
		}
	case "JOIN":
		if strings.EqualFold(m.Nick(), s.nick) {
			s.setChannel(m.Param(0), ChannelJoined)
		}
	case "PART":
		if strings.EqualFold(m.Nick(), s.nick) {
			s.setChannel(m.Param(0), ChannelParted)
		}
	case "KICK":
		if strings.EqualFold(m.Param(1), s.nick) {
			s.setChannel(m.Param(0), ChannelJoining)
			return s.join(m.Param(0))
		}
	case "INVITE":
		if name := s.channelKey(m.Param(1)); name != "" {
			return s.join(name)
		}
	case "473": // invite only
		s.setChannel(m.Param(1), ChannelWaitingInvite)
	case "471", "474", "475", "403", "405", "476", "477":
		s.setChannel(m.Param(1), ChannelFailed)
	case "PRIVMSG":
		target := m.Param(0)
		if s.channelKey(target) == "" || s.h.Message == nil {
			return nil
		}
		at, ok := m.Time()
		if !ok {
			at = time.Now()
		}
		s.h.Message(ChannelMessage{Channel: s.channelKey(target), Nick: m.Nick(), Text: m.Trailing(), At: at})
	}
	return nil
}

func (s *session) handleCAP(m Message) error {
	sub := strings.ToUpper(m.Param(1))
	switch sub {
	case "LS":
		// A multi-line LS has "*" before the last parameter.
		if m.Param(2) == "*" {
			if strings.Contains(" "+m.Param(3)+" ", " sasl") {
				return s.send("CAP REQ :sasl")
			}
			return nil
		}
		for _, capability := range strings.Fields(m.Trailing()) {
			if name, _, _ := strings.Cut(capability, "="); name == "sasl" {
				return s.send("CAP REQ :sasl")
			}
		}
		return ErrAuth // SASL configured but not offered
	case "ACK":
		if strings.Contains(" "+m.Trailing()+" ", " sasl ") || strings.TrimSpace(m.Trailing()) == "sasl" {
			return s.send("AUTHENTICATE PLAIN")
		}
	case "NAK":
		return ErrAuth
	}
	return nil
}

func (s *session) endCAP() error {
	if s.capDone {
		return nil
	}
	s.capDone = true
	return s.send("CAP END")
}

// afterIdentify sends the invite command and joins the channels.
func (s *session) afterIdentify() {
	if s.status.State == StateConnected {
		return
	}
	s.identified = true
	if bot, msg, ok := strings.Cut(strings.TrimSpace(s.cfg.InviteCommand), " "); ok && bot != "" {
		_ = s.send("PRIVMSG %s :%s", bot, strings.TrimSpace(msg))
	}
	s.setState(StateConnected, "")
	for _, c := range s.cfg.Channels {
		_ = s.join(c.Name)
	}
}

func (s *session) join(name string) error {
	for _, c := range s.cfg.Channels {
		if !strings.EqualFold(c.Name, name) {
			continue
		}
		s.setChannel(c.Name, ChannelJoining)
		if c.Key != "" {
			return s.send("JOIN %s %s", c.Name, c.Key)
		}
		return s.send("JOIN %s", c.Name)
	}
	return nil
}
