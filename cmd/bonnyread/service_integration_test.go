package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestServiceLifecycle installs the core as a real OS service, starts it,
// waits for /livez, stops and uninstalls it, and checks that the data
// directory survives (DEP-030..DEP-037, E1.8 groundwork). It changes the
// machine, so it runs only when BONNYREAD_SERVICE_BINARY names a built
// bonnyread binary: the Service workflow runs it as root on Linux (system
// unit), as the runner user on macOS (LaunchAgent) and as an administrator on
// Windows (SCM, NT SERVICE\bonnyread). Once the service is live it runs
// `bonnyread healthcheck`, checks the pre-migration backup the core wrote at
// startup (DEP-093) and calls the local endpoint (API-091).
func TestServiceLifecycle(t *testing.T) {
	built := os.Getenv("BONNYREAD_SERVICE_BINARY")
	if built == "" {
		t.Skip("set BONNYREAD_SERVICE_BINARY to run the OS service lifecycle test")
	}
	var installDir, data string
	switch runtime.GOOS {
	case "linux":
		if os.Geteuid() != 0 {
			t.Fatal("the Linux service lifecycle test installs a system unit and must run as root")
		}
		// Outside /home and /tmp: the unit has ProtectHome and PrivateTmp.
		installDir, data = "/usr/local/libexec/bonnyread-it", "/var/lib/bonnyread-it"
	case "darwin":
		installDir, data = t.TempDir(), filepath.Join(t.TempDir(), "data")
	case "windows":
		installDir = filepath.Join(os.Getenv("ProgramFiles"), "bonnyread-it")
		data = filepath.Join(os.Getenv("ProgramData"), "bonnyread-it")
	default:
		t.Skipf("no service manager test for %s", runtime.GOOS)
	}
	for _, dir := range []string{installDir, data} {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
	}
	binary := filepath.Join(installDir, filepath.Base(built))
	copyExecutable(t, built, binary)

	secrets := filepath.Join(data, "secrets")
	for _, dir := range []string{secrets, filepath.Join(data, "downloads"), filepath.Join(data, "library")} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	for name, value := range map[string]string{"indexer": "it-indexer-key", "nzbfast": "it-nzbfast-key", "owner": "it-owner-passphrase-0f3a9c"} {
		if err := os.WriteFile(filepath.Join(secrets, name), []byte(value+"\n"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	listen := freeLoopbackAddress(t)
	args := []string{"service", "install", "--data", data,
		"--env", "BONNYREAD_LISTEN=" + listen,
		"--env", "BONNYREAD_INDEXER_URL=http://127.0.0.1:9",
		"--env", "BONNYREAD_INDEXER_KEY_FILE=" + filepath.Join(secrets, "indexer"),
		"--env", "BONNYREAD_NZBFAST_URL=http://127.0.0.1:9",
		"--env", "BONNYREAD_NZBFAST_KEY_FILE=" + filepath.Join(secrets, "nzbfast"),
		"--env", "BONNYREAD_DOWNLOAD_DIR=" + filepath.Join(data, "downloads"),
		"--env", "BONNYREAD_LIBRARY_DIR=" + filepath.Join(data, "library"),
		"--env", "BOOTSTRAP_OWNER_USERNAME=owner",
		"--env", "BOOTSTRAP_OWNER_PASSWORD_FILE=" + filepath.Join(secrets, "owner"),
	}
	switch runtime.GOOS {
	case "linux":
		if invoker := os.Getenv("SUDO_USER"); invoker != "" {
			args = append(args, "--grant-pairing", invoker)
		}
	case "windows":
		// The installer passes the installing user's SID (DEP-031, F1).
		args = append(args, "--grant-pairing", currentUserSID(t))
	}

	t.Cleanup(func() { _, _ = serviceCommand(binary, "uninstall") })
	if out, err := serviceCommand(binary, args...); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	if runtime.GOOS == "linux" {
		unit, err := os.ReadFile("/etc/systemd/system/bonnyread.service")
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range []string{"User=bonnyread", "NoNewPrivileges=yes", "ProtectSystem=full", "ProtectHome=read-only", "PrivateTmp=yes", "ReadWritePaths=" + data} {
			if !strings.Contains(string(unit), line) {
				t.Errorf("unit lacks %q:\n%s", line, unit)
			}
		}
	}
	expectStatus(t, binary, "stopped")

	if out, err := serviceCommand(binary, "start"); err != nil {
		t.Fatalf("start: %v\n%s", err, out)
	}
	if !waitLive(listen, true, 2*time.Minute) {
		t.Fatalf("the service did not become live on %s\n%s", listen, serviceLogs(data))
	}
	expectStatus(t, binary, "running")
	healthcheck := exec.Command(binary, "healthcheck")
	healthcheck.Env = append(os.Environ(), "BONNYREAD_LISTEN="+listen)
	if out, err := healthcheck.CombinedOutput(); err != nil {
		t.Fatalf("healthcheck: %v\n%s", err, out)
	}
	// The first start migrates an empty database, which the core protects
	// with a durable pre-migration snapshot (DEP-093) written by the service
	// account.
	if snapshots, _ := filepath.Glob(filepath.Join(data, "state", "backups", "pre-*.db")); len(snapshots) == 0 {
		t.Errorf("no pre-migration backup in %s\n%s", filepath.Join(data, "state", "backups"), serviceLogs(data))
	}
	switch runtime.GOOS {
	case "linux":
		socket := filepath.Join(data, "state", "run", "bonnyread.sock")
		if info, err := os.Stat(socket); err != nil || info.Mode()&os.ModeSocket == 0 {
			t.Errorf("local endpoint %s: %v", socket, err)
		}
	case "windows":
		// The named pipe of a core running as NT SERVICE\bonnyread answers
		// the granted (and elevated) runner user.
		if status, body, err := localEndpointGet(`\\.\pipe\bonnyread`, "/api/v1/meta"); err != nil || status != http.StatusOK {
			t.Errorf("GET /api/v1/meta over the named pipe: %d %v\n%s\n%s", status, err, body, serviceLogs(data))
		}
	}

	if out, err := serviceCommand(binary, "stop"); err != nil {
		t.Fatalf("stop: %v\n%s", err, out)
	}
	if !waitLive(listen, false, time.Minute) {
		t.Fatal("the service still answers after stop")
	}
	if out, err := serviceCommand(binary, "uninstall"); err != nil {
		t.Fatalf("uninstall: %v\n%s", err, out)
	}
	expectStatus(t, binary, "not installed")
	// Uninstalling keeps the data directory and database (DEP-030).
	kept := filepath.Join(data, "state", "bonnyread.sqlite3")
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("data removed with the service: %v", err)
	}
}

func serviceCommand(binary string, args ...string) (string, error) {
	if args[0] != "service" {
		args = append([]string{"service"}, args...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, binary, args...).CombinedOutput()
	return string(out), err
}

func expectStatus(t *testing.T, binary, want string) {
	t.Helper()
	var out string
	for range 20 {
		var err error
		out, err = serviceCommand(binary, "status")
		if err == nil && strings.TrimSpace(out) == want {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("status = %q, want %q", strings.TrimSpace(out), want)
}

func waitLive(listen string, want bool, limit time.Duration) bool {
	client := &http.Client{Timeout: 2 * time.Second}
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(time.Second) {
		response, err := client.Get("http://" + listen + "/livez")
		live := err == nil && response.StatusCode/100 == 2
		if err == nil {
			response.Body.Close()
		}
		if live == want {
			return true
		}
	}
	return false
}

func freeLoopbackAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return "127.0.0.1:" + strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
}

func copyExecutable(t *testing.T, from, to string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	source, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	target, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(target, source); err != nil {
		t.Fatal(err)
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}
}

// serviceLogs collects what the service manager captured, for failures.
func serviceLogs(data string) string {
	var logs bytes.Buffer
	switch runtime.GOOS {
	case "linux":
		out, _ := exec.Command("journalctl", "-u", "bonnyread", "--no-pager", "-n", "80").CombinedOutput()
		logs.Write(out)
		out, _ = exec.Command("systemctl", "status", "bonnyread", "--no-pager").CombinedOutput()
		logs.Write(out)
	case "darwin":
		home, _ := os.UserHomeDir()
		for _, name := range []string{"bonnyread.out.log", "bonnyread.err.log"} {
			content, _ := os.ReadFile(filepath.Join(home, "Library", "Logs", name))
			fmt.Fprintf(&logs, "== %s\n%s\n", name, content)
		}
	case "windows":
		content, err := os.ReadFile(filepath.Join(data, "logs", "bonnyread.log"))
		fmt.Fprintf(&logs, "== bonnyread.log (%v)\n%s\n", err, content)
		for _, command := range [][]string{
			{"sc.exe", "queryex", "bonnyread"},
			{"sc.exe", "qc", "bonnyread"},
			{"reg.exe", "query", `HKLM\SYSTEM\CurrentControlSet\Services\bonnyread`, "/v", "Environment"},
			{"icacls.exe", data},
			{"cmd.exe", "/c", "dir", "/s", data},
			{"wevtutil.exe", "qe", "System", "/q:*[System[Provider[@Name='Service Control Manager']]]", "/c:8", "/rd:true", "/f:text"},
			{"wevtutil.exe", "qe", "Application", "/q:*[System[Provider[@Name='bonnyread']]]", "/c:8", "/rd:true", "/f:text"},
		} {
			out, err := exec.Command(command[0], command[1:]...).CombinedOutput()
			fmt.Fprintf(&logs, "== %s (%v)\n%s\n", strings.Join(command, " "), err, out)
		}
	}
	return logs.String()
}
