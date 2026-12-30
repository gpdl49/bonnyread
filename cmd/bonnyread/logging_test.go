package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/logging"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
)

func TestServerStdout(t *testing.T) {
	if os.Getenv("BONNYREAD_TEST_STDOUT_HELPER") == "1" {
		os.Args = os.Args[:1]
		main()
		os.Exit(0)
	}
	if runtime.GOOS == "windows" {
		t.Skip("the test sends an interrupt to stop the server subprocess")
	}

	dir := t.TempDir()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestServerStdout$")
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"BONNYREAD_TEST_STDOUT_HELPER=1",
		"BONNYREAD_STATE_DIR=" + filepath.Join(dir, "state"),
		"BONNYREAD_DOWNLOAD_DIR=" + filepath.Join(dir, "downloads"),
		"BONNYREAD_LIBRARY_DIR=" + filepath.Join(dir, "library"),
		"BONNYREAD_HTTP_ADDR=" + address,
		"BONNYREAD_NODE_ID=stdout-fixture",
		"BONNYREAD_PROFILE_DEFAULTS=false",
		"BONNYREAD_SETUP_URL_LOG=true",
	}
	for _, name := range []string{"downloads", "library"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	var plain, logs int
	var setupSecret string
	var ready bool
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := scanner.Text()
		if _, secret, ok := strings.Cut(line, "/setup#t="); strings.HasPrefix(line, "http://127.0.0.1:") && ok {
			plain++
			setupSecret = secret
			continue
		}
		var record struct {
			Node  string `json:"node"`
			Msg   string `json:"msg"`
			Error string `json:"error"`
		}
		if json.Unmarshal(scanner.Bytes(), &record) != nil || record.Node != "stdout-fixture" {
			t.Fatal("server stdout contains unexpected plain output or lacks its node field")
		}
		if setupSecret != "" && strings.Contains(line, setupSecret) {
			t.Fatal("setup credential in a log record")
		}
		logs++
		if record.Msg == "Bonnyread stopped" {
			t.Logf("server stopped: %s", logging.Scrub(record.Error))
		}
		if record.Msg == "Bonnyread ready" {
			ready = true
			if err := cmd.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("server process: %v", err)
	}
	if !ready || plain != 1 || logs == 0 || len(setupSecret) != 43 {
		t.Fatalf("ready=%t, %d setup lines and %d JSON records", ready, plain, logs)
	}
}

func TestAdminKeyStdout(t *testing.T) {
	if os.Getenv("BONNYREAD_TEST_ADMIN_STDOUT_HELPER") == "1" {
		os.Args = []string{os.Args[0], "admin", "create-service-account", "--preset", "metrics"}
		main()
		os.Exit(0)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAdminKeyStdout$")
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"BONNYREAD_TEST_ADMIN_STDOUT_HELPER=1",
		"BONNYREAD_STATE_DIR=" + filepath.Join(t.TempDir(), "state"),
		"BONNYREAD_NODE_ID=admin-fixture",
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatalf("admin command failed: %v", err)
	}
	// Provisioning writes audit log records. Only the generated key is on
	// stdout, where scripts can read it without filtering the records.
	if !regexp.MustCompile(`^brk_[a-z2-7]{16}_[A-Za-z0-9_-]{43}\n$`).Match(stdout) {
		t.Fatal("admin stdout should contain exactly one API key line")
	}
	var audit bool
	for line := range bytes.SplitSeq(stderr.Bytes(), []byte{'\n'}) {
		var record struct {
			Node string `json:"node"`
			Msg  string `json:"msg"`
		}
		if json.Unmarshal(line, &record) == nil && record.Msg == "Audit event" && record.Node == "admin-fixture" {
			audit = true
		}
	}
	if !audit {
		t.Fatal("admin stderr did not contain a structured audit record")
	}
	if bytes.Contains(stderr.Bytes(), bytes.TrimSpace(stdout)) {
		t.Fatal("admin generated key was logged to stderr")
	}
}

func TestBootstrapLoggingOptions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bonnyread.log")
	t.Setenv("BONNYREAD_LOG_FILE", path)
	t.Setenv("BONNYREAD_LOG_FORMAT", "text")
	t.Setenv("BONNYREAD_LOG_LEVEL", "warn")
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	closeLog, err := configureLogging([]string{"healthcheck"})
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()

	const secret = "synthetic-bootstrap-log-secret"
	metrics.Secrets.Add(secret)
	slog.Info("below configured level")
	slog.Warn("configured stderr and log file", "example", secret)

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	result := string(raw)
	if !strings.Contains(result, "level=WARN") || !strings.Contains(result, metrics.Marker) ||
		strings.Contains(result, secret) || strings.Contains(result, "below configured level") {
		t.Fatal("file output did not apply the configured log format, level and redaction")
	}
}
