package main

import (
	"crypto/x509"
	_ "embed"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

//go:embed envoy.yaml
var envoyConfig string

func startEnvoy(t *testing.T, binary, upstream string) (string, *http.Client) {
	t.Helper()
	_, port, err := net.SplitHostPort(strings.TrimPrefix(upstream, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeFile := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	tlsFixture := httptest.NewTLSServer(http.NotFoundHandler())
	tlsFixture.Close()
	cert := tlsFixture.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	certFile := writeFile("cert.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}))
	keyFile := writeFile("key.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}))
	config := strings.NewReplacer("CERT_FILE", strconv.Quote(certFile), "KEY_FILE", strconv.Quote(keyFile), "BACKEND_PORT", port)
	configFile := writeFile("envoy.yaml", []byte(config.Replace(envoyConfig)))
	adminFile := filepath.Join(dir, "admin-address")
	logFile := writeFile("envoy.log", nil)
	log, err := os.OpenFile(logFile, os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	cmd := exec.Command(binary, "-c", configFile, "--admin-address-path", adminFile,
		"--concurrency", "1", "--disable-hot-restart", "--log-level", "warning")
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			data, _ := os.ReadFile(logFile)
			t.Logf("Envoy log:\n%s", data)
		}
	})

	adminClient := &http.Client{Timeout: 250 * time.Millisecond}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		address, err := os.ReadFile(adminFile)
		if err == nil {
			resp, err := adminClient.Get("http://" + strings.TrimSpace(string(address)) + "/listeners?format=json")
			if err == nil {
				var status struct {
					Listeners []struct {
						LocalAddress struct {
							SocketAddress struct {
								Port int `json:"port_value"`
							} `json:"socket_address"`
						} `json:"local_address"`
					} `json:"listener_statuses"`
				}
				err := json.NewDecoder(resp.Body).Decode(&status)
				_ = resp.Body.Close()
				if err == nil && len(status.Listeners) == 1 {
					port := status.Listeners[0].LocalAddress.SocketAddress.Port
					if port > 0 {
						transport := tlsFixture.Client().Transport.(*http.Transport).Clone()
						transport.ForceAttemptHTTP2 = true
						t.Cleanup(transport.CloseIdleConnections)
						return "https://127.0.0.1:" + strconv.Itoa(port), &http.Client{Transport: transport}
					}
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("Envoy did not expose the fixture listener within 5 seconds")
	return "", nil
}

func TestSSEThroughEnvoy(t *testing.T) {
	binary := os.Getenv("SPIKE_ENVOY")
	if binary == "" {
		t.Skip("set SPIKE_ENVOY to the extracted kgateway Envoy executable")
	}
	server, events := startTestServer(t, heartbeat)
	base, client := startEnvoy(t, binary, server.URL)
	qualifyStream(t, client, base, events, 2)
}
