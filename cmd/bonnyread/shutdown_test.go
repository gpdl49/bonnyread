//go:build unix

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const shutdownChild = "BONNYREAD_TEST_SHUTDOWN_CHILD"

func TestShutdownCommandChild(t *testing.T) {
	if os.Getenv(shutdownChild) != "1" {
		t.Skip("subprocess entry point")
	}
	os.Args = os.Args[:1]
	main()
}

func TestCommandShutdownStreamsAndSlowHTTP(t *testing.T) {
	process := startShutdownCommand(t, "600ms")
	request, err := http.NewRequestWithContext(process.ctx, http.MethodPost, process.origin+"/api/v1/auth/login",
		strings.NewReader(`{"username":"fixture-owner","password":"fixture shutdown password"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", process.origin)
	request.Header.Set("Content-Type", "application/json")
	login, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	login.Body.Close()
	if login.StatusCode != http.StatusNoContent || len(login.Cookies()) != 2 {
		t.Fatalf("fixture login returned %d with %d cookies", login.StatusCode, len(login.Cookies()))
	}
	request, err = http.NewRequestWithContext(process.ctx, http.MethodGet, process.origin+"/api/v1/events?topics=shutdown-fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.AddCookie(login.Cookies()[0])
	stream, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	if stream.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d", stream.StatusCode)
	}
	reader := bufio.NewReader(stream.Body)
	for _, want := range []string{"retry: 3000\n", "\n"} {
		if line, err := reader.ReadString('\n'); err != nil || line != want {
			t.Fatalf("initial SSE frame = %q, %v", line, err)
		}
	}
	slow, err := net.DialTimeout("tcp", strings.TrimPrefix(process.origin, "http://"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer slow.Close()
	if _, err := fmt.Fprint(slow, "GET / HTTP/1.1\r\nHost: "); err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	if err := process.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	process.waitReadyStatus(http.StatusServiceUnavailable)
	body, err := io.ReadAll(reader)
	if err != nil || string(body) != "retry: 3000\n\n" {
		t.Fatalf("closing SSE frame = %q, %v", body, err)
	}
	if err := process.wait(); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > 600*time.Millisecond+2*time.Second+shutdownClosingBudget {
		t.Fatalf("process took %s to exit with SSE and an incomplete HTTP request", elapsed)
	}
	if err := slow.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := slow.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("slow connection after exit: %v", err)
	}
	if _, err := os.Stat(process.marker); !os.IsNotExist(err) {
		t.Fatalf("unclean marker after graceful shutdown: %v", err)
	}
}

func TestCommandSecondSignalExitsDuringDrain(t *testing.T) {
	process := startShutdownCommand(t, "15s")
	if err := process.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	process.waitReadyStatus(http.StatusServiceUnavailable)
	started := time.Now()
	if err := process.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := process.wait(); !errors.As(err, &exit) || exit.ExitCode() != 128+int(syscall.SIGINT) {
		t.Fatalf("second signal exit: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("second signal took %s", elapsed)
	}
	if _, err := os.Stat(process.marker); err != nil {
		t.Fatalf("second signal must leave the recovery marker: %v", err)
	}
}

type shutdownProcess struct {
	t      *testing.T
	ctx    context.Context
	cmd    *exec.Cmd
	origin string
	marker string
	log    string
	waited bool
}

func startShutdownCommand(t *testing.T, drain string) *shutdownProcess {
	t.Helper()
	addr := freeLoopbackAddress(t)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	t.Cleanup(cancel)
	tmp := t.TempDir()
	password := filepath.Join(tmp, "password")
	if err := os.WriteFile(password, []byte("fixture shutdown password"), 0600); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(tmp, "subprocess.log")
	out, err := os.Create(log)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestShutdownCommandChild$")
	cmd.Dir = tmp
	cmd.Stdout, cmd.Stderr = out, out
	environ := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return key == "BONNYREAD_DB_DSN" || key == "BONNYREAD_DB_DSN_FILE"
	})
	cmd.Env = append(environ,
		shutdownChild+"=1", "GORACE=atexit_sleep_ms=0",
		"BONNYREAD_HTTP_ADDR="+addr, "BONNYREAD_BASE_URL=http://"+addr,
		"BONNYREAD_DATA_DIR="+tmp,
		"BONNYREAD_STATE_DIR="+filepath.Join(tmp, "state"), "BONNYREAD_NODE_ID=shutdown-command",
		"BONNYREAD_READINESS_DRAIN="+drain, "BONNYREAD_SHUTDOWN_GRACE=2s",
		"BONNYREAD_BOOTSTRAP_OWNER_USERNAME=fixture-owner", "BONNYREAD_BOOTSTRAP_OWNER_PASSWORD_FILE="+password,
		"BONNYREAD_PROFILE_DEFAULTS=false",
	)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	process := &shutdownProcess{t: t, ctx: ctx, cmd: cmd, origin: "http://" + addr,
		marker: filepath.Join(tmp, "state", ".unclean-shutdown"), log: log}
	t.Cleanup(func() {
		if !process.waited {
			_ = cmd.Process.Kill()
			_ = process.wait()
		}
		if t.Failed() {
			out, _ := os.ReadFile(process.log)
			t.Logf("subprocess log:\n%s", out)
		}
	})
	process.waitReadyStatus(http.StatusNoContent)
	return process
}

func (p *shutdownProcess) wait() error {
	p.waited = true
	return p.cmd.Wait()
}

func (p *shutdownProcess) waitReadyStatus(want int) {
	p.t.Helper()
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	ctx, cancel := context.WithTimeout(p.ctx, 20*time.Second)
	defer cancel()
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.origin+"/readyz", nil)
		if err != nil {
			p.t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(request)
		if err == nil {
			response.Body.Close()
			if response.StatusCode == want {
				return
			}
		}
		select {
		case <-ctx.Done():
			p.t.Fatalf("readiness never returned %d", want)
		case <-ticker.C:
		}
	}
}
