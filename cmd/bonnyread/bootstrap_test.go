package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func envLookup(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, present := values[name]
		return value, present
	}
}

func TestBootstrapNames(t *testing.T) {
	var output bytes.Buffer
	log := slog.New(slog.NewTextHandler(&output, &slog.HandlerOptions{Level: slog.LevelError}))
	const marker = "synthetic-private-value"
	environ := []string{
		"BONNYREAD_HTP_ADDR=" + marker,
		"BONNYREAD_UNRECOGNIZED_OPTION=" + marker,
		"BONNYREAD_TEST_POSTGRES_DSN=" + marker,
		"BONNYREAD_E2E_KEEP=1",
		"BONNYREAD_DB_DSN_FILE=" + marker,
		"OTEL_EXPORTER_OTLP_ENDPOINT=" + marker,
	}
	for old, replacement := range renamedBootstrapKeys {
		err := reportBootstrapNames([]string{old + "=" + marker}, log)
		if err == nil || !strings.Contains(err.Error(), old+" was renamed to "+replacement) || strings.Contains(err.Error(), marker) {
			t.Errorf("expected redacted rename error for %s", old)
		}
	}
	if err := reportBootstrapNames(environ, log); err != nil {
		t.Fatal(err)
	}
	got := output.String()
	for _, want := range []string{"level=WARN", "name=BONNYREAD_HTP_ADDR suggestion=BONNYREAD_HTTP_ADDR", "name=BONNYREAD_UNRECOGNIZED_OPTION"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing warning detail %q", want)
		}
	}
	for _, unwanted := range []string{marker, "BONNYREAD_TEST_POSTGRES_DSN", "BONNYREAD_E2E_KEEP", "BONNYREAD_DB_DSN_FILE", "OTEL_EXPORTER_OTLP_ENDPOINT"} {
		if strings.Contains(got, unwanted) {
			t.Fatal("logged a value or reported a recognized variable")
		}
	}
}

func TestBootstrapSecretFiles(t *testing.T) {
	const secret = "synthetic-private-value"
	for name, key := range bootstrapKeys {
		if key.file == noFile {
			continue
		}
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "secret")
			fileVar := name + "_FILE"
			values := map[string]string{fileVar: file}
			lookup := envLookup(values)
			check := func(wants ...string) {
				t.Helper()
				_, err := readBootstrap(name, lookup)
				if err == nil || strings.Contains(err.Error(), secret) {
					t.Fatal("expected a redacted error")
				}
				for _, want := range wants {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("missing diagnostic for %q", want)
					}
				}
			}
			values[name] = ""
			check(name, fileVar)
			values[name] = secret
			check(name, fileVar)
			delete(values, name)
			check(fileVar, fmt.Sprintf("%q", file))
			if err := os.WriteFile(file, []byte("\r\n"), 0600); err != nil {
				t.Fatal(err)
			}
			check(fileVar, fmt.Sprintf("%q", file), "empty")
			if err := os.WriteFile(file, []byte(secret+"\r\n"), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := readBootstrap(name, lookup)
			if err != nil || got.value != secret || got.file != file {
				t.Fatal("failed to read the file and trim the trailing newline")
			}
		})
	}
}

func TestBootstrapValidationAndWiring(t *testing.T) {
	for name, value := range map[string]string{
		"BONNYREAD_ADMIN_ADDR":               "not-an-address",
		"BONNYREAD_HTTP_ADDR":                ":0",
		"BONNYREAD_BASE_URL":                 "https://user:synthetic-private-value@example.test/",
		"BONNYREAD_DB_MAX_CONNS":             "0",
		"BONNYREAD_ARGON2_MEMORY_KIB":        "19455",
		"BONNYREAD_ARGON2_TIME":              "1",
		"BONNYREAD_ARGON2_PARALLELISM":       "256",
		"BONNYREAD_LOG_FORMAT":               "yaml",
		"BONNYREAD_MIGRATE":                  "sometimes",
		"BONNYREAD_PPROF":                    "sometimes",
		"BONNYREAD_SHUTDOWN_GRACE":           "-5s",
		"BONNYREAD_BOOTSTRAP_OWNER_PASSWORD": "synthetic-private-value",
	} {
		_, err := loadBootstrap(envLookup(map[string]string{name: value}))
		if err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "synthetic-private-value") {
			t.Errorf("expected redacted validation error for %s", name)
		}
	}

	for name, value := range map[string]string{
		"BONNYREAD_DB_DSN":        "synthetic-private-value",
		"BONNYREAD_DB_LISTEN_DSN": "synthetic-private-value",
		"BONNYREAD_OIDC_SEED":     `[{"slug":"synthetic-private-value","clientSecret":"synthetic-private-value"}]`,
	} {
		cfg, err := loadBootstrap(envLookup(map[string]string{name: value}))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = serverConfig(cfg, nil); err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "synthetic-private-value") {
			t.Errorf("expected redacted validation error for %s", name)
		}
	}

	for _, separatePool := range []bool{false, true} {
		values := map[string]string{
			"BONNYREAD_DB_DSN":       "postgres://fixture@127.0.0.1/database",
			"BONNYREAD_DB_MAX_CONNS": "2",
		}
		if separatePool {
			values["BONNYREAD_DB_LISTEN_DSN"] = values["BONNYREAD_DB_DSN"]
		}
		cfg, err := loadBootstrap(envLookup(values))
		if err != nil {
			t.Fatal(err)
		}
		_, err = serverConfig(cfg, nil)
		if separatePool && err != nil {
			t.Fatal(err)
		}
		if !separatePool && (err == nil || !strings.Contains(err.Error(), "BONNYREAD_DB_MAX_CONNS")) {
			t.Fatal("expected the shared pool to reserve connections for LISTEN")
		}
	}

	cfg, err := loadBootstrap(envLookup(map[string]string{
		"BONNYREAD_BASE_URL":                 "https://example.test:8443/media/",
		"BONNYREAD_ARGON2_TIME":              "2",
		"BONNYREAD_NZBFAST_REMOVE_COMPLETED": "false",
	}))
	if err != nil {
		t.Fatal(err)
	}
	got, err := serverConfig(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.PublicOrigin != "https://example.test:8443" || got.MountPath != "/media" ||
		got.ListenAddress != "127.0.0.1:7979" || got.PasswordHash.Iterations != 2 ||
		got.PasswordHash.MemoryKiB != 65536 || !got.NZBFastKeepCompleted || got.NZBFastKeepFailed {
		t.Fatal("bootstrap defaults or overrides were lost before opening the server")
	}
}

func TestBootstrapDownloadUnresolvedAfter(t *testing.T) {
	const name = "BONNYREAD_DOWNLOAD_UNRESOLVED_AFTER"
	for _, test := range []struct {
		value string
		want  time.Duration
	}{
		{"", time.Hour},
		{"90m", 90 * time.Minute},
		{"1m", time.Minute},
	} {
		cfg, err := loadBootstrap(envLookup(map[string]string{name: test.value}))
		if err != nil {
			t.Fatal(err)
		}
		appConfig, err := serverConfig(cfg, nil)
		if err != nil || appConfig.DownloadUnresolvedAfter != test.want {
			t.Fatalf("unresolved duration = %v, want %v (%v)", appConfig.DownloadUnresolvedAfter, test.want, err)
		}
	}
	for _, invalid := range []string{"1ns", "59s", "0s", "-1s", "later"} {
		_, err := loadBootstrap(envLookup(map[string]string{name: invalid}))
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("accepted invalid unresolved duration %q: %v", invalid, err)
		}
	}
}

func TestBootstrapShutdownGrace(t *testing.T) {
	for _, test := range []struct {
		value    string
		fallback time.Duration
		want     time.Duration
	}{
		{"", 25 * time.Second, 25 * time.Second},
		{"", 20 * time.Second, 20 * time.Second},
		{"0", 20 * time.Second, 0},
		{"17s", 25 * time.Second, 17 * time.Second},
	} {
		cfg, err := loadBootstrap(envLookup(map[string]string{"BONNYREAD_SHUTDOWN_GRACE": test.value}))
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.shutdownGrace(test.fallback); got != test.want {
			t.Fatalf("shutdown grace = %v, want %v", got, test.want)
		}
	}
}

func TestBootstrapReference(t *testing.T) {
	const start = "<!-- bootstrap reference -->\n"
	const end = "\n<!-- end bootstrap reference -->"
	guide, err := os.ReadFile("../../docs/operations.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, started := strings.Cut(string(guide), start)
	table, _, ended := strings.Cut(table, end)
	var want strings.Builder
	want.WriteString("| Variable | Default | Secret | File support | Description |\n| --- | --- | --- | --- | --- |\n")
	for _, name := range slices.Sorted(maps.Keys(bootstrapKeys)) {
		key := bootstrapKeys[name]
		if key.secret && key.defaultValue != "" {
			t.Errorf("%s has a secret default", name)
		}
		if key.file != noFile && !key.secret {
			t.Errorf("%s accepts _FILE but is not marked secret", name)
		}
		defaultText := "Empty"
		if key.defaultValue != "" {
			defaultText = fmt.Sprintf("`%s`", key.defaultValue)
		}
		file := "—"
		if key.file != noFile {
			file = fmt.Sprintf("`%s_FILE`", name)
		}
		fmt.Fprintf(&want, "| `%s` | %s | %t | %s | %s |\n", name, defaultText, key.secret, file, key.description)
	}
	if !started || !ended || table != want.String() {
		t.Error("the bootstrap reference in docs/operations.md differs from bootstrapKeys")
	}
}

func TestBootstrapNamesInDeploymentFiles(t *testing.T) {
	root := os.DirFS("../..")
	known := append(bootstrapNames(), toolingKeys...)
	variable := regexp.MustCompile(`\bBONNYREAD_[A-Z0-9_]+\b`)
	check := func(path string) {
		t.Helper()
		data, err := fs.ReadFile(root, path)
		if err != nil {
			t.Error(err)
			return
		}
		for _, name := range variable.FindAllString(string(data), -1) {
			if !slices.Contains(known, name) {
				t.Errorf("%s uses undeclared name %s", path, name)
			}
		}
	}

	entries, err := fs.ReadDir(root, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if name := entry.Name(); !entry.IsDir() &&
			(strings.HasPrefix(name, "Dockerfile") || strings.Contains(name, "compose") || name == "README.md") {
			check(name)
		}
	}
	for _, dir := range []string{"charts", "scripts", "build", "docs", ".github/workflows", "testdata/kubernetes-rehearsal"} {
		err := fs.WalkDir(root, dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			switch path {
			case "docs/audit", "docs/analysis", "docs/reviews", "docs/verification":
				return fs.SkipDir
			case "docs/delivery-plan.md", "docs/design/restructure.md", "docs/decisions.md":
				return nil
			}
			if entry.Type().IsRegular() {
				check(path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
