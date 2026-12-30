package notify

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationdelivery"
)

const (
	smtpDialTimeout = 10 * time.Second
	smtpTimeout     = 15 * time.Second
	maxRecipients   = 20
)

// DefaultSMTPPort is the conventional port of each connection security mode.
func DefaultSMTPPort(security string) int {
	switch security {
	case contract.SecurityImplicitTLS:
		return 465
	case contract.SecuritySTARTTLS:
		return 587
	default:
		return 25
	}
}

// loopbackHost reports whether host names this machine. Plaintext SMTP is
// accepted only for such a host, and the dialled address is checked again.
func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// ValidateEmail checks email settings. Messages are user-facing.
func ValidateEmail(settings contract.Email) error {
	host := settings.Host
	if host == "" || len(host) > 253 || strings.ContainsAny(host, " \t\r\n/@:?#") && net.ParseIP(strings.Trim(host, "[]")) == nil {
		return errors.New("Enter the SMTP server host name or IP address without a scheme or port.")
	}
	if settings.Port < 1 || settings.Port > 65535 {
		return errors.New("Enter an SMTP port between 1 and 65535.")
	}
	switch settings.Security {
	case contract.SecurityImplicitTLS, contract.SecuritySTARTTLS:
	case contract.SecurityNone:
		if !loopbackHost(host) {
			return errors.New("Plaintext SMTP is allowed only to localhost. Use implicit TLS or STARTTLS for other servers.")
		}
	default:
		return errors.New("Choose implicit TLS, STARTTLS or plaintext to localhost.")
	}
	if _, err := parseAddress(settings.From); err != nil {
		return errors.New("Enter a valid From address.")
	}
	if len(settings.To) == 0 || len(settings.To) > maxRecipients {
		return fmt.Errorf("Enter between 1 and %d To addresses.", maxRecipients)
	}
	for _, to := range settings.To {
		if _, err := parseAddress(to); err != nil {
			return errors.New("Enter valid To addresses.")
		}
	}
	if settings.ReplyTo != "" {
		if _, err := parseAddress(settings.ReplyTo); err != nil {
			return errors.New("Enter a valid Reply-To address.")
		}
	}
	return nil
}

func parseAddress(value string) (*mail.Address, error) {
	if strings.ContainsAny(value, "\r\n") || len(value) > 320 {
		return nil, errors.New("invalid address")
	}
	return mail.ParseAddress(value)
}

// heloName is the instance host, or an address literal (RFC 5321 §4.1.3)
// when the instance URL names an IP address.
func (s *Service) heloName() string {
	u, err := url.Parse(s.Instance.URL)
	if err != nil || u.Hostname() == "" || strings.ContainsAny(u.Hostname(), " \r\n") {
		return "localhost"
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil {
		if ip.To4() != nil {
			return "[" + ip.String() + "]"
		}
		return "[IPv6:" + ip.String() + "]"
	}
	return u.Hostname()
}

func (s *Service) sendEmail(ctx context.Context, target *ent.NotificationTarget, id string, event contract.Envelope, test bool) (outcome, error) {
	settings := target.Email
	if ValidateEmail(settings) != nil {
		return outcome{status: notificationdelivery.StatusFailed, failure: "email_settings_invalid"}, nil
	}
	rendered, err := Render(TemplateFor(target.Templates, event.Type), event)
	if err != nil {
		return outcome{status: notificationdelivery.StatusFailed, failure: "template_render_failed"}, nil
	}
	message, err := buildMessage(settings, rendered, id, event, test, s.now())
	if err != nil {
		return outcome{status: notificationdelivery.StatusFailed, failure: "email_settings_invalid"}, nil
	}
	return s.smtpSend(ctx, target, message)
}

var errPlaintextRefused = errors.New("plaintext SMTP requires a direct loopback connection")

type smtpStage int

const (
	stageConnect smtpStage = iota
	stageTLS
	stageAuth
	stageSend
)

type smtpFailure struct {
	stage smtpStage
	err   error
}

func (s *Service) smtpSend(ctx context.Context, target *ent.NotificationTarget, message []byte) (outcome, error) {
	proxy, _, err := settings.Proxy(ctx, s.db.Catalog, settings.Notifications(), target.ProxyID)
	if err != nil {
		return outcome{}, err
	}
	err = s.smtpDeliver(ctx, target.Email, target.SMTPUsername, target.SMTPPassword, message, proxy)
	if err == nil {
		return outcome{status: notificationdelivery.StatusSent, attempted: true}, nil
	}
	if ctx.Err() != nil {
		return outcome{}, ctx.Err()
	}
	// Never persist SMTP reply text: a server can echo credentials.
	failure := smtpFailure{stage: stageSend, err: err}
	errors.As(err, &failure)
	result := outcome{status: notificationdelivery.StatusRetrying, attempted: true}
	var reply *textproto.Error
	switch {
	case errors.Is(err, errPlaintextRefused):
		result.status, result.failure = notificationdelivery.StatusFailed, "smtp_plaintext_refused"
	case errors.Is(err, errSTARTTLSUnavailable):
		result.status, result.failure = notificationdelivery.StatusFailed, "smtp_starttls_unavailable"
	case errors.Is(err, errAuthUnsupported):
		result.status, result.failure = notificationdelivery.StatusFailed, "smtp_auth_unsupported"
	case errors.As(err, &reply) && reply.Code >= 400 && reply.Code < 500:
		result.failure = "smtp_temporary_failure"
	case errors.As(err, &reply) && failure.stage == stageAuth:
		result.status, result.failure = notificationdelivery.StatusFailed, "smtp_auth_failed"
	case errors.As(err, &reply):
		result.status, result.failure = notificationdelivery.StatusFailed, "smtp_rejected"
	case failure.stage == stageTLS || isTLSError(err):
		result.failure = "smtp_tls_failed"
	case failure.stage == stageAuth:
		result.status, result.failure = notificationdelivery.StatusFailed, "smtp_auth_failed"
	default:
		result.failure = "smtp_unreachable"
	}
	return result, nil
}

func (f smtpFailure) Error() string { return f.err.Error() }
func (f smtpFailure) Unwrap() error { return f.err }

func at(stage smtpStage, err error) error {
	if err == nil {
		return nil
	}
	return smtpFailure{stage: stage, err: err}
}

func isTLSError(err error) bool {
	var record tls.RecordHeaderError
	var alert tls.AlertError
	var verify *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	var hostname x509.HostnameError
	return errors.As(err, &record) || errors.As(err, &alert) || errors.As(err, &verify) ||
		errors.As(err, &unknown) || errors.As(err, &hostname)
}

var (
	errSTARTTLSUnavailable = errors.New("server does not offer STARTTLS")
	errAuthUnsupported     = errors.New("server offers no supported authentication mechanism")
)

func (s *Service) smtpDeliver(ctx context.Context, settings contract.Email, username, password string, message []byte, proxy *httpx.Proxy) error {
	host := strings.Trim(settings.Host, "[]")
	dialer := &net.Dialer{Timeout: smtpDialTimeout}
	if settings.Security == contract.SecurityNone {
		if proxy != nil || !loopbackHost(host) {
			return errPlaintextRefused
		}
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			ip, _, err := net.SplitHostPort(address)
			if err != nil || net.ParseIP(ip) == nil || !net.ParseIP(ip).IsLoopback() {
				return errPlaintextRefused
			}
			return nil
		}
	}
	dial := dialer.DialContext
	if proxy != nil {
		var err error
		dial, err = httpx.Dialer(proxy, nil)
		if err != nil {
			return at(stageConnect, err)
		}
	}
	deadline := time.Now().Add(smtpTimeout)
	if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	conn, err := dial(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(settings.Port)))
	if err != nil {
		return at(stageConnect, err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(deadline); err != nil {
		return at(stageConnect, err)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()

	config := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, RootCAs: s.smtpRoots}
	if settings.Security == contract.SecurityImplicitTLS {
		secure := tls.Client(conn, config)
		if err := secure.HandshakeContext(ctx); err != nil {
			return at(stageTLS, err)
		}
		conn = secure
	}
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return at(stageConnect, err)
	}
	defer client.Close()
	if err := client.Hello(s.heloName()); err != nil {
		return at(stageConnect, err)
	}
	if settings.Security == contract.SecuritySTARTTLS {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return errSTARTTLSUnavailable
		}
		if err := client.StartTLS(config); err != nil {
			return at(stageTLS, err)
		}
	}
	if username != "" || password != "" {
		ok, mechanisms := client.Extension("AUTH")
		var auth smtp.Auth
		switch {
		case !ok:
			return errAuthUnsupported
		case hasMechanism(mechanisms, "PLAIN"):
			auth = smtp.PlainAuth("", username, password, host)
		case hasMechanism(mechanisms, "LOGIN"):
			auth = &loginAuth{username: username, password: password, host: host}
		default:
			return errAuthUnsupported
		}
		if err := client.Auth(auth); err != nil {
			return at(stageAuth, err)
		}
	}
	from, err := parseAddress(settings.From)
	if err != nil {
		return err
	}
	if err := client.Mail(from.Address); err != nil {
		return at(stageSend, err)
	}
	for _, raw := range settings.To {
		to, err := parseAddress(raw)
		if err != nil {
			return err
		}
		if err := client.Rcpt(to.Address); err != nil {
			return at(stageSend, err)
		}
	}
	writer, err := client.Data()
	if err != nil {
		return at(stageSend, err)
	}
	if _, err := writer.Write(message); err != nil {
		return at(stageSend, err)
	}
	if err := writer.Close(); err != nil {
		return at(stageSend, err)
	}
	// The message is accepted once DATA completes; a failed QUIT is not a
	// reason to send it again.
	_ = client.Quit()
	return nil
}

func hasMechanism(list, name string) bool {
	for _, mechanism := range strings.Fields(list) {
		if strings.EqualFold(mechanism, name) {
			return true
		}
	}
	return false
}

// loginAuth implements the widely deployed LOGIN mechanism with the same
// encryption rule as smtp.PlainAuth.
type loginAuth struct {
	username, password, host string
	step                     int
}

func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS && !loopbackHost(server.Name) {
		return "", nil, errors.New("unencrypted connection")
	}
	if server.Name != a.host {
		return "", nil, errors.New("wrong host name")
	}
	a.step = 0
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(_ []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	a.step++
	switch a.step {
	case 1:
		return []byte(a.username), nil
	case 2:
		return []byte(a.password), nil
	default:
		return nil, errors.New("unexpected LOGIN challenge")
	}
}

func headerAddress(value string) (string, error) {
	address, err := parseAddress(value)
	if err != nil {
		return "", err
	}
	return address.String(), nil
}

func buildMessage(settings contract.Email, rendered Rendered, deliveryID string, event contract.Envelope, test bool, now time.Time) ([]byte, error) {
	from, err := parseAddress(settings.From)
	if err != nil {
		return nil, err
	}
	recipients := make([]string, 0, len(settings.To))
	for _, to := range settings.To {
		formatted, err := headerAddress(to)
		if err != nil {
			return nil, err
		}
		recipients = append(recipients, formatted)
	}
	domain := "bonnyread.invalid"
	if _, host, ok := strings.Cut(from.Address, "@"); ok && host != "" {
		domain = host
	}
	var out bytes.Buffer
	header := func(name, value string) {
		out.WriteString(name + ": " + value + "\r\n")
	}
	header("From", from.String())
	// Fold the recipient list so no header line exceeds the RFC 5322 limit.
	header("To", strings.Join(recipients, ",\r\n "))
	if settings.ReplyTo != "" {
		replyTo, err := headerAddress(settings.ReplyTo)
		if err != nil {
			return nil, err
		}
		header("Reply-To", replyTo)
	}
	header("Subject", mime.QEncoding.Encode("utf-8", rendered.Subject))
	header("Date", now.UTC().Format(time.RFC1123Z))
	header("Message-ID", "<"+deliveryID+"@"+domain+">")
	header("MIME-Version", "1.0")
	header("Auto-Submitted", "auto-generated")
	header("X-Bonnyread-Event", event.Type)
	header("X-Bonnyread-Delivery", deliveryID)
	if test {
		header("X-Bonnyread-Test", "true")
	}
	if rendered.HTML == "" {
		header("Content-Type", "text/plain; charset=utf-8")
		header("Content-Transfer-Encoding", "quoted-printable")
		out.WriteString("\r\n")
		if err := writeQuotedPrintable(&out, rendered.Text); err != nil {
			return nil, err
		}
		return out.Bytes(), nil
	}
	var boundary [12]byte
	_, _ = rand.Read(boundary[:])
	parts := multipart.NewWriter(&out)
	if err := parts.SetBoundary("bonnyread-" + hex.EncodeToString(boundary[:])); err != nil {
		return nil, err
	}
	header("Content-Type", "multipart/alternative; boundary="+parts.Boundary())
	out.WriteString("\r\n")
	for _, part := range []struct{ kind, body string }{{"text/plain", rendered.Text}, {"text/html", rendered.HTML}} {
		writer, err := parts.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {part.kind + "; charset=utf-8"},
			"Content-Transfer-Encoding": {"quoted-printable"},
		})
		if err != nil {
			return nil, err
		}
		if err := writeQuotedPrintable(writer, part.body); err != nil {
			return nil, err
		}
	}
	if err := parts.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func writeQuotedPrintable(w io.Writer, body string) error {
	encoder := quotedprintable.NewWriter(w)
	if _, err := io.WriteString(encoder, body); err != nil {
		return err
	}
	return encoder.Close()
}
