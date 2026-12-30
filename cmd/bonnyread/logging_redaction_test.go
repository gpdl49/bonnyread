package main

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/logging"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type stringer string

func (s stringer) String() string { return string(s) }

type logValuer string

func (v logValuer) LogValue() slog.Value {
	return slog.GroupValue(slog.String("detail", string(v)))
}

type recursiveLogValuer struct{}

func (r recursiveLogValuer) LogValue() slog.Value {
	return slog.GroupValue(slog.Any("nested", r))
}

type secretShape struct {
	name  string
	value string
	hide  []string
}

var shapes = []secretShape{
	{"userinfo", "https://fixture-user:fixture-password@tracker.invalid/release", []string{"fixture-user", "fixture-password"}},
	{"query", "/api?t=public&api%6bey=fixture-api&passkey=fixture-pass&token=fixture-token", []string{"fixture-api", "fixture-pass", "fixture-token"}},
	{"authorization", "Authorization: Basic Zml4dHVyZTpuZXZlcg==", []string{"Zml4dHVyZTpuZXZlcg=="}},
	{"cookie", "Cookie: session=fixture-cookie; other=fixture-second", []string{"fixture-cookie", "fixture-second"}},
	{"bearer", "upstream rejected Bearer fixture.bearer.token", []string{"fixture.bearer.token"}},
	{"tracker path", "https://tracker.invalid/private/1e0cdaa842a14a9da2e39a05abcdb123/announce.php", []string{"1e0cdaa842a14a9da2e39a05abcdb123"}},
	{"announce suffix", "udp://tracker.invalid:80/announce/fixture-announce-secret", []string{"fixture-announce-secret"}},
	{"setup fragment", "https://server.invalid/base/setup#t=fixture-bootstrap", []string{"fixture-bootstrap"}},
	{"escaped registered", "invalid value fixture%20escaped%2Bregistry", []string{"fixture%20escaped%2Bregistry"}},
	{"registered", "upstream returned fixture-registered-secret", []string{"fixture-registered-secret"}},
	{"device prefix", "login with brd_fixture-device-secret", []string{"brd_fixture-device-secret"}},
}

func TestSecretShapes(t *testing.T) {
	metrics.Secrets.Add("fixture-registered-secret", "fixture escaped+registry")
	for _, terminal := range []bool{false, true} {
		for _, shape := range shapes {
			t.Run(fmt.Sprintf("terminal=%t/%s", terminal, shape.name), func(t *testing.T) {
				var out bytes.Buffer
				logger := logging.New(&out, terminal, "test-node", nil)
				for name, write := range map[string]func(){
					"message":       func() { logger.Info(shape.value) },
					"attribute":     func() { logger.Info("value", "value", shape.value) },
					"nested group":  func() { logger.Info("value", slog.Group("one", slog.Group("two", "value", shape.value))) },
					"wrapped error": func() { logger.Error("upstream failed", "error", fmt.Errorf("wrapped: %w", errors.New(shape.value))) },
					"stringer":      func() { logger.Info("value", "value", stringer(shape.value)) },
					"log valuer":    func() { logger.WithGroup("bound").With("value", logValuer(shape.value)).Info("value") },
					"key":           func() { logger.Info("value", slog.String(shape.value, "present")) },
				} {
					out.Reset()
					write()
					assertScrubbed(t, out.String(), shape.hide)
					if !strings.Contains(out.String(), metrics.Marker) {
						t.Errorf("%s: missing redaction marker", name)
					}
				}
			})
		}
	}
}

func assertScrubbed(t *testing.T, output string, secrets []string) {
	t.Helper()
	for i, secret := range secrets {
		if strings.Contains(output, secret) {
			t.Errorf("fixture credential %d found in log output", i)
		}
	}
}

func TestStructuredSecrets(t *testing.T) {
	for _, terminal := range []bool{false, true} {
		var out bytes.Buffer
		logger := logging.New(&out, terminal, "test-node", nil)
		logger.Info("settings",
			"headers", http.Header{
				"Authorization": {"Basic header-secret-fixture"},
				"Cookie":        {"session=cookie-secret-fixture"},
				"Content-Type":  {"application/json"},
			},
			"settings", struct {
				Visible string
				Hidden  string `secret:"true"`
			}{"ordinary-setting", "tagged-secret-fixture"},
			"wrapped", model.NewSecret("typed-secret-fixture"),
		)
		logger.Info("recursive fixture", "value", recursiveLogValuer{})
		logger.WithGroup("Authorization").With("kind", "secret-group-fixture").Info("headers", "token", "nested-secret-fixture")
		assertScrubbed(t, out.String(), []string{"header-secret-fixture", "cookie-secret-fixture", "tagged-secret-fixture", "typed-secret-fixture", "secret-group-fixture", "nested-secret-fixture"})
		for _, field := range []string{"ordinary-setting", "application/json", metrics.Marker} {
			if !strings.Contains(out.String(), field) {
				t.Errorf("structured output is missing %s", field)
			}
		}
	}
}

func TestRuntimeRegistrationAndOrdinaryValues(t *testing.T) {
	const first = "rotating-key-fixture-one"
	const second = "rotating-key-fixture-two"
	for _, terminal := range []bool{false, true} {
		var out bytes.Buffer
		logger := logging.New(&out, terminal, "test-node", nil)
		bound := logger.WithGroup("client").With("pair", first+":"+second)
		metrics.Secrets.Add(first)
		bound.Info("before rotation")
		assertScrubbed(t, out.String(), []string{first})
		out.Reset()
		metrics.Secrets.Add(second)
		bound.Info("after rotation")
		assertScrubbed(t, out.String(), []string{first, second})
		values := []string{
			"Bearer.Of.Bad.News.S02E03",
			"Cookie Monster (2026)",
			"token_count=42",
			"/library/034f322aa0f84faabab917e5ade88000/announce.mkv",
			"https://tracker.invalid/releases/034f322aa0f84faabab917e5ade88000?q=cats",
			"file@example.invalid",
		}
		for _, value := range values {
			logger.Info(value)
			if !strings.Contains(out.String(), value) {
				t.Errorf("ordinary value was changed: %s", value)
			}
		}
	}
}

func TestStandardLoggerAndPanicOutput(t *testing.T) {
	for _, terminal := range []bool{false, true} {
		var out bytes.Buffer
		previous := slog.Default()
		writer, flags, prefix := log.Writer(), log.Flags(), log.Prefix()
		t.Cleanup(func() {
			slog.SetDefault(previous)
			log.SetOutput(writer)
			log.SetFlags(flags)
			log.SetPrefix(prefix)
		})
		logger := logging.New(&out, terminal, "test-node", nil)
		slog.SetDefault(logger)
		log.Print("client Authorization: Secure unsupported-scheme-fixture")
		log.Print("http: panic serving 127.0.0.1:80: nil pointer dereference; Bearer http-panic-secret-fixture\ngoroutine fixture stack")
		logger.Error("JobExecutor: panic recovery", "panic_val", "index out of range at https://tracker.invalid/announce?passkey=river-first-panic-fixture")
		logger.Info("JobExecutor: Job panicked", "error", "worker panic at https://tracker.invalid/?token=river-second-panic-fixture")
		assertScrubbed(t, out.String(), []string{"unsupported-scheme-fixture", "http-panic-secret-fixture", "river-first-panic-fixture", "river-second-panic-fixture"})
		if strings.Count(out.String(), "\n") != 4 {
			t.Error("expected four log records")
		}
		for _, detail := range []string{"127.0.0.1:80: nil pointer dereference", "fixture stack", "index out of range", "worker panic"} {
			if !strings.Contains(out.String(), detail) {
				t.Errorf("panic diagnostic %q was lost", detail)
			}
		}
	}
}
