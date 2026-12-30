package notify

import (
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/httpx/testproxy"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/egressproxy"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationdelivery"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
)

const (
	smtpUser     = "synthetic-smtp-user"
	smtpPassword = "synthetic-smtp-password-value"
)

func emailTarget(server *fakeSMTP, security string) *ent.NotificationTarget {
	return &ent.NotificationTarget{
		ID: "email", Name: "Email", Impl: notificationtarget.ImplEmail, Enabled: true,
		Email: contract.Email{Host: "127.0.0.1", Port: server.port(), Security: security,
			From: "Bonnyread <bonnyread@example.invalid>", To: []string{"ops@example.invalid", "Ada <ada@example.invalid>"},
			ReplyTo: "help@example.invalid"},
	}
}

func testService(t *testing.T, server *fakeSMTP) *Service {
	t.Helper()
	_, service, _ := openNotificationStore(t, t.TempDir(), Options{Instance: contract.Instance{Name: "Synthetic", URL: "http://127.0.0.1:7979"}})
	service.smtpRoots = server.roots
	return service
}

func sendTestEmail(t *testing.T, service *Service, target *ent.NotificationTarget) outcome {
	t.Helper()
	event := contract.NewEnvelope(contract.Test, service.Instance, service.testSource(target, "synthetic"), time.Now())
	result, err := service.send(t.Context(), target, "0193a000-0000-7000-8000-000000000001", event, true)
	requireOK(t, err)
	return result
}

func decodeParts(t *testing.T, header map[string][]string, body string) map[string]string {
	t.Helper()
	media, params, err := mime.ParseMediaType(header["Content-Type"][0])
	requireOK(t, err)
	if media != "multipart/alternative" {
		t.Fatalf("content type = %s", media)
	}
	parts := map[string]string{}
	reader := multipart.NewReader(strings.NewReader(body), params["boundary"])
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			return parts
		}
		requireOK(t, err)
		content, err := io.ReadAll(quotedprintable.NewReader(part))
		requireOK(t, err)
		kind, _, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
		parts[kind] = string(content)
	}
}

func TestEmailSTARTTLSWithAuthentication(t *testing.T) {
	server := newFakeSMTP(t, func(s *fakeSMTP) { s.starttls, s.username, s.password = true, smtpUser, smtpPassword })
	service := testService(t, server)
	target := emailTarget(server, contract.SecuritySTARTTLS)
	target.SMTPUsername, target.SMTPPassword = smtpUser, smtpPassword
	target.Templates = []contract.Template{{EventType: contract.Test, Subject: "Ünïcode test from {{instance.name}}",
		Text: "Plain {{event.type}}", HTML: "<p>{{instance.url}}</p>"}}
	result := sendTestEmail(t, service, target)
	if result.status != notificationdelivery.StatusSent || !result.attempted || result.failure != "" {
		t.Fatalf("result = %+v", result)
	}
	messages := server.received()
	if len(messages) != 1 {
		t.Fatalf("received %d messages", len(messages))
	}
	message := messages[0]
	if !message.TLS || message.User != smtpUser || message.From != "bonnyread@example.invalid" ||
		strings.Join(message.To, ",") != "ops@example.invalid,ada@example.invalid" {
		t.Fatalf("envelope = %+v", message)
	}
	header, body := readMessage(t, message.Data)
	subject, err := new(mime.WordDecoder).DecodeHeader(header.Get("Subject"))
	requireOK(t, err)
	if subject != "Ünïcode test from Synthetic" || header.Get("X-Bonnyread-Test") != "true" ||
		header.Get("X-Bonnyread-Event") != contract.Test || header.Get("Reply-To") != "<help@example.invalid>" ||
		header.Get("Message-Id") != "<0193a000-0000-7000-8000-000000000001@example.invalid>" ||
		header.Get("Auto-Submitted") != "auto-generated" {
		t.Fatalf("headers = %v (subject %q)", header, subject)
	}
	parts := decodeParts(t, header, body)
	if parts["text/plain"] != "Plain notification.test" || parts["text/html"] != "<p>http://127.0.0.1:7979</p>" {
		t.Fatalf("parts = %#v", parts)
	}
	if transcript := server.log(); strings.Index(transcript, "STARTTLS") < 0 || strings.Index(transcript, "AUTH") < strings.Index(transcript, "STARTTLS") ||
		!strings.HasPrefix(transcript, "EHLO [127.0.0.1]\n") {
		t.Fatalf("unexpected SMTP transcript:\n%s", transcript)
	}
}

func TestEmailImplicitTLSAndLoginAuthentication(t *testing.T) {
	server := newFakeSMTP(t, func(s *fakeSMTP) { s.implicit, s.username, s.password = true, smtpUser, smtpPassword })
	service := testService(t, server)
	target := emailTarget(server, contract.SecurityImplicitTLS)
	target.SMTPUsername, target.SMTPPassword = smtpUser, smtpPassword
	// Exercise LOGIN directly; the fake offers PLAIN first.
	auth := &loginAuth{username: smtpUser, password: smtpPassword, host: "127.0.0.1"}
	if result := sendTestEmail(t, service, target); result.status != notificationdelivery.StatusSent {
		t.Fatalf("result = %+v", result)
	}
	messages := server.received()
	if len(messages) != 1 || !messages[0].TLS || messages[0].User != smtpUser {
		t.Fatalf("messages = %+v", messages)
	}
	header, body := readMessage(t, messages[0].Data)
	parts := decodeParts(t, header, body)
	if !strings.Contains(parts["text/plain"], "test notification from Synthetic") || !strings.Contains(parts["text/html"], "<h2") {
		t.Fatalf("default test template not used: %#v", parts)
	}
	if first, _ := auth.Next(nil, true); string(first) != smtpUser {
		t.Fatal("LOGIN did not send the username first")
	}
	if second, _ := auth.Next(nil, true); string(second) != smtpPassword {
		t.Fatal("LOGIN did not send the password second")
	}
}

func TestEmailRefusesPlaintextAndMissingSTARTTLS(t *testing.T) {
	for _, host := range []string{"smtp.example.invalid", "192.0.2.1", "10.0.0.1"} {
		settings := contract.Email{Host: host, Port: 25, Security: contract.SecurityNone, From: "a@example.invalid", To: []string{"b@example.invalid"}}
		if err := ValidateEmail(settings); err == nil || !strings.Contains(err.Error(), "Plaintext") {
			t.Fatalf("plaintext to %s accepted: %v", host, err)
		}
	}
	for _, host := range []string{"localhost", "127.0.0.1", "::1"} {
		if err := ValidateEmail(contract.Email{Host: host, Port: 25, Security: contract.SecurityNone, From: "a@example.invalid", To: []string{"b@example.invalid"}}); err != nil {
			t.Fatalf("plaintext to %s refused: %v", host, err)
		}
	}

	// The send path refuses as well, without dialling, if stored settings
	// somehow name a remote host.
	plain := newFakeSMTP(t, nil)
	service := testService(t, plain)
	target := emailTarget(plain, contract.SecurityNone)
	target.Email.Host = "192.0.2.1"
	result, err := service.smtpSend(t.Context(), target, []byte("x"))
	requireOK(t, err)
	if result.status != notificationdelivery.StatusFailed || result.failure != "smtp_plaintext_refused" {
		t.Fatalf("result = %+v", result)
	}
	// Plaintext to a loopback server works when explicitly chosen.
	target.Email.Host = "127.0.0.1"
	if result := sendTestEmail(t, service, target); result.status != notificationdelivery.StatusSent {
		t.Fatalf("loopback plaintext = %+v", result)
	}

	// A server that does not offer STARTTLS never receives credentials.
	noTLS := newFakeSMTP(t, func(s *fakeSMTP) { s.username, s.password = smtpUser, smtpPassword })
	target = emailTarget(noTLS, contract.SecuritySTARTTLS)
	target.SMTPUsername, target.SMTPPassword = smtpUser, smtpPassword
	result = sendTestEmail(t, service, target)
	if result.status != notificationdelivery.StatusFailed || result.failure != "smtp_starttls_unavailable" {
		t.Fatalf("result = %+v", result)
	}
	if strings.Contains(noTLS.log(), "AUTH") || len(noTLS.received()) != 0 {
		t.Fatalf("credentials or mail sent without TLS: %s", noTLS.log())
	}

	// An untrusted certificate fails closed and is retried.
	untrusted := newFakeSMTP(t, func(s *fakeSMTP) { s.implicit = true })
	service.smtpRoots = nil
	result = sendTestEmail(t, service, emailTarget(untrusted, contract.SecurityImplicitTLS))
	if result.status != notificationdelivery.StatusRetrying || result.failure != "smtp_tls_failed" {
		t.Fatalf("result = %+v", result)
	}
}

func TestEmailAuthenticationFailureNeverEchoesCredentials(t *testing.T) {
	server := newFakeSMTP(t, func(s *fakeSMTP) { s.starttls, s.username, s.password, s.echoAuth = true, smtpUser, "other", true })
	service := testService(t, server)
	target := emailTarget(server, contract.SecuritySTARTTLS)
	target.SMTPUsername, target.SMTPPassword = smtpUser, smtpPassword
	result := sendTestEmail(t, service, target)
	if result.status != notificationdelivery.StatusFailed || result.failure != "smtp_auth_failed" {
		t.Fatalf("result = %+v", result)
	}
	encoded, err := json.Marshal(map[string]any{"failure": result.failure, "output": result.output})
	requireOK(t, err)
	if strings.Contains(string(encoded), smtpPassword) || strings.Contains(string(encoded), smtpUser) {
		t.Fatalf("outcome echoes credentials: %s", encoded)
	}
	if strings.Contains(target.String(), smtpPassword) || strings.Contains(target.String(), smtpUser) {
		t.Fatal("target string form exposes SMTP credentials")
	}
}

func TestEmailRetriesTemporaryFailureThroughDeliveryPipeline(t *testing.T) {
	server := newFakeSMTP(t, func(s *fakeSMTP) { s.starttls = true; s.failMail.Store(1) })
	ctx := t.Context()
	dir := t.TempDir()
	options := Options{Instance: contract.Instance{Name: "Synthetic", URL: "http://127.0.0.1:7979"}}
	db, service, stop := openNotificationStore(t, dir, options)
	service.smtpRoots = server.roots
	target := emailTarget(server, contract.SecuritySTARTTLS)
	requireOK(t, db.Catalog.NotificationTarget.Create().SetID("email").SetName("Email").SetImpl(notificationtarget.ImplEmail).
		SetUrls([]string{}).SetScriptArgs([]string{}).SetEmail(target.Email).
		SetTemplates([]contract.Template{{EventType: contract.FileImported, Subject: "Imported {{data.file.path}}", Text: "{{data.releaseTitle}}"}}).
		Exec(ctx))
	requireOK(t, db.Catalog.NotificationSubscription.Create().SetTargetID("email").SetEventPattern(contract.FileImported).SetFilter(contract.Filter{}).Exec(ctx))
	source := movieSource()
	source.Data = json.RawMessage(`{"downloadId":"fixture","releaseTitle":"Synthetic.Release","targets":[{"itemId":"42","slot":"1080p"}],` +
		`"reason":"synthetic-upstream-detail","file":{"id":"1","rootId":"movies","path":"Movie (2024)/Movie.mkv","sizeBytes":12}}`)
	requireOK(t, db.Transact(ctx, func(tx *store.Tx) error {
		return tx.Publish(ctx, "notifications", contract.FileImported, source)
	}))
	requireOK(t, db.Queue.Start(ctx))
	var jobID int64
	await(t, func() bool {
		jobs, err := db.Queue.JobList(ctx, river.NewJobListParams().Kinds((deliverArgs{}).Kind()))
		requireOK(t, err)
		if len(jobs.Jobs) != 1 || jobs.Jobs[0].State != rivertype.JobStateScheduled {
			return false
		}
		if delay := time.Until(jobs.Jobs[0].ScheduledAt); delay < 50*time.Second || delay > 61*time.Second {
			t.Fatalf("first backoff = %s, want about one minute", delay)
		}
		jobID = jobs.Jobs[0].ID
		return true
	})
	first, err := db.Catalog.NotificationDelivery.Query().Only(ctx)
	requireOK(t, err)
	if first.Status != notificationdelivery.StatusRetrying || first.Error != "smtp_temporary_failure" || first.Attempt != 1 {
		t.Fatalf("first delivery = %+v", first)
	}
	stop()

	db, restarted, stop := openNotificationStore(t, dir, options)
	defer stop()
	restarted.smtpRoots = server.roots
	restarted.now = func() time.Time { return time.Now().Add(61 * time.Second) }
	_, err = db.Queue.JobRetry(ctx, jobID)
	requireOK(t, err)
	requireOK(t, db.Queue.Start(ctx))
	await(t, func() bool {
		row, err := db.Catalog.NotificationDelivery.Query().Only(ctx)
		requireOK(t, err)
		return row.Status == notificationdelivery.StatusSent && row.Attempt == 2
	})
	messages := server.received()
	if len(messages) != 1 {
		t.Fatalf("received %d messages", len(messages))
	}
	header, body := readMessage(t, messages[0].Data)
	if header.Get("Subject") != "Imported Movie (2024)/Movie.mkv" || header.Get("X-Bonnyread-Delivery") != first.DeliveryID ||
		header.Get("X-Bonnyread-Test") != "" || header.Get("Content-Type") != "text/plain; charset=utf-8" ||
		strings.TrimSpace(body) != "Synthetic.Release" || strings.Contains(messages[0].Data, "synthetic-upstream-detail") {
		t.Fatalf("message = %q", messages[0].Data)
	}
	target2, err := db.Catalog.NotificationTarget.Get(ctx, "email")
	requireOK(t, err)
	if target2.Failures != 0 || target2.DisabledUntil != nil {
		t.Fatalf("backoff not cleared after success: %+v", target2)
	}
}

func TestEmailHeadersStayWithinLineLimits(t *testing.T) {
	to := make([]string, maxRecipients)
	for i := range to {
		to[i] = "Recipient with a fairly long display name " + strings.Repeat("x", i) + " <recipient@example.invalid>"
	}
	settings := contract.Email{Host: "localhost", Port: 25, Security: contract.SecurityNone, From: "Bonnyread <b@example.invalid>", To: to}
	if err := ValidateEmail(settings); err != nil {
		t.Fatal(err)
	}
	template := contract.Template{EventType: contract.Grabbed, Subject: strings.Repeat("Ünïcode {{data.releaseTitle}} ", 20), Text: "x"}
	rendered, err := Render(template, SyntheticEvent(contract.Grabbed, contract.Instance{}, time.Now()))
	requireOK(t, err)
	if len(rendered.Subject) > maxRenderedSubject {
		t.Fatalf("subject is %d bytes", len(rendered.Subject))
	}
	message, err := buildMessage(settings, rendered, "delivery", contract.NewEnvelope(contract.Grabbed, contract.Instance{}, contract.Source{}, time.Now()), false, time.Now())
	requireOK(t, err)
	for _, line := range strings.Split(string(message), "\r\n") {
		if len(line) > 998 {
			t.Fatalf("message line is %d characters: %.80s…", len(line), line)
		}
	}
	header, _ := readMessage(t, string(message))
	subject, err := new(mime.WordDecoder).DecodeHeader(header.Get("Subject"))
	requireOK(t, err)
	if subject != rendered.Subject {
		t.Fatalf("subject round trip = %q", subject)
	}
	for _, instance := range []struct{ url, helo string }{
		{"http://127.0.0.1:7979", "[127.0.0.1]"}, {"http://[::1]:7979/app", "[IPv6:::1]"},
		{"https://media.example.invalid/bonnyread", "media.example.invalid"}, {"", "localhost"},
	} {
		service := &Service{Options: Options{Instance: contract.Instance{URL: instance.url}}}
		if got := service.heloName(); got != instance.helo {
			t.Fatalf("heloName(%q) = %q, want %q", instance.url, got, instance.helo)
		}
	}
}

func TestEmailUsesNotificationProxy(t *testing.T) {
	server := newFakeSMTP(t, func(s *fakeSMTP) { s.starttls = true })
	service := testService(t, server)
	target := emailTarget(server, contract.SecuritySTARTTLS)
	blocked := testproxy.BlockedTarget(t)
	proxyURL := testproxy.New(t, "http", blocked, server.listener.Addr().String())
	_, port, err := net.SplitHostPort(blocked)
	requireOK(t, err)
	target.Email.Port, err = strconv.Atoi(port)
	requireOK(t, err)

	const proxyID = "smtp-proxy"
	proxies := service.db.Catalog.EgressProxy
	requireOK(t, proxies.Create().SetID(proxyID).SetName("SMTP proxy").SetKind(egressproxy.KindHTTP).
		SetURL(proxyURL).SetIsDefault(true).SetDefaultKinds([]string{"notifications"}).Exec(t.Context()))

	if got := sendTestEmail(t, service, target); got.status != notificationdelivery.StatusSent {
		t.Fatalf("SMTP through default proxy: %+v", got)
	}
	requireOK(t, proxies.UpdateOneID(proxyID).SetDefaultKinds([]string{}).AddVersion(1).Exec(t.Context()))
	if got := sendTestEmail(t, service, target); got.failure != "smtp_unreachable" {
		t.Fatalf("SMTP without default proxy: %+v", got)
	}
	target.ProxyID = new(proxyID)
	if got := sendTestEmail(t, service, target); got.status != notificationdelivery.StatusSent {
		t.Fatalf("SMTP through explicit proxy: %+v", got)
	}
	target.Email.Security = contract.SecurityNone
	if got := sendTestEmail(t, service, target); got.failure != "smtp_plaintext_refused" {
		t.Fatalf("plaintext SMTP through proxy: %+v", got)
	}
	if messages := server.received(); len(messages) != 2 || !messages[0].TLS || !messages[1].TLS {
		t.Fatal("expected two SMTP messages over TLS through the proxy")
	}
}
