package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/metrics"
)

type bootstrapKey struct {
	defaultValue string
	secret       bool
	file         fileMode
	description  string
	validate     func(string) error
}

type fileMode int

const (
	noFile fileMode = iota
	optionalFile
	fileOnly
)

const defaultDataDir = "."
const defaultBaseURL = "http://127.0.0.1:7979"

var bootstrapKeys = map[string]bootstrapKey{
	"BONNYREAD_ADMIN_ADDR":                 {"", false, noFile, "Optional admin HTTP listener.", validateAddress},
	"BONNYREAD_ADOPTION_ROOTS":             {"", false, noFile, "OS-separated list of additional writable library roots.", nil},
	"BONNYREAD_ALLOW_SCRIPTS":              {"true", false, noFile, "Allow script notification targets.", validateBool},
	"BONNYREAD_ARGON2_MEMORY_KIB":          {"65536", false, noFile, "Password hashing memory in KiB, at least 19456.", validateInt(19456, 1<<32-1)},
	"BONNYREAD_ARGON2_PARALLELISM":         {"2", false, noFile, "Password hashing lanes.", validateInt(1, 255)},
	"BONNYREAD_ARGON2_TIME":                {"3", false, noFile, "Password hashing iterations, at least 2.", validateInt(2, 1<<32-1)},
	"BONNYREAD_AUDIT_RETENTION_DAYS":       {"180", false, noFile, "Audit retention in days, at least 7.", validateInt(7, 1<<31-1)},
	"BONNYREAD_BACKUP_DIR":                 {"", false, noFile, "Archive directory. Defaults to the backups directory under the state directory.", nil},
	"BONNYREAD_BACKUP_IMPORT_MAX_BYTES":    {"68719476736", false, noFile, "Maximum logical archive upload size in bytes.", validateInt(1, 1<<40)},
	"BONNYREAD_BACKUP_INTERVAL":            {"", false, noFile, "Interval between automatic SQLite backups. Empty disables scheduling.", validateDuration(time.Nanosecond)},
	"BONNYREAD_BACKUP_MAX_AGE":             {"", false, noFile, "Maximum automatic backup age. Empty disables this age check.", validateDuration(time.Nanosecond)},
	"BONNYREAD_BACKUP_PASSPHRASE":          {"", true, optionalFile, "Passphrase for encrypted backups.", nil},
	"BONNYREAD_BASE_URL":                   {defaultBaseURL, false, noFile, "External HTTP or HTTPS URL, including the optional mount path.", validateBaseURL},
	"BONNYREAD_BLACKHOLE_NAMESPACE_ID":     {"", false, noFile, "Torrent blackhole filesystem namespace UUID.", nil},
	"BONNYREAD_BLACKHOLE_NODE_ID":          {"", false, noFile, "Torrent blackhole node UUID.", nil},
	"BONNYREAD_BOOTSTRAP_OWNER_OIDC_GROUP": {"", false, noFile, "OIDC group whose first signing-in member becomes Owner.", nil},
	"BONNYREAD_BOOTSTRAP_OWNER_PASSWORD":   {"", true, fileOnly, "Initial Owner password. Set only the _FILE form.", nil},
	"BONNYREAD_BOOTSTRAP_OWNER_USERNAME":   {"", false, noFile, "Initial Owner username.", nil},
	"BONNYREAD_DATA_DIR":                   {defaultDataDir, false, noFile, "Installation data directory. The image sets /data.", nil},
	"BONNYREAD_DB_DSN":                     {"", true, optionalFile, "PostgreSQL connection URL. Helm supplies it. Empty selects development SQLite.", nil},
	"BONNYREAD_DB_LISTEN_DSN":              {"", true, optionalFile, "Direct or session-pooled PostgreSQL connection URL for LISTEN. Empty uses the main DSN.", nil},
	"BONNYREAD_DB_MAX_CONNS":               {"20", false, noFile, "Maximum connections in the main PostgreSQL pool. At least 4 when it also serves LISTEN sessions, or 2 with a separate LISTEN pool.", validateInt(2, 1<<31-1)},
	"BONNYREAD_DOWNLOAD_DIR":               {"", false, noFile, "Download directory. Empty uses the downloads directory under the state directory.", nil},
	"BONNYREAD_DOWNLOAD_UNRESOLVED_AFTER":  {"1h", false, noFile, "Time before unresolved downloads or pending cleanup raise a health issue.", validateDuration(time.Minute)},
	"BONNYREAD_HTTP_ADDR":                  {"127.0.0.1:7979", false, noFile, "Main HTTP listener. The image sets 0.0.0.0:7979.", validateAddress},
	"BONNYREAD_INDEXER_KEY":                {"", true, optionalFile, "Bootstrap indexer API key.", nil},
	"BONNYREAD_INDEXER_URL":                {"", false, noFile, "Bootstrap indexer URL.", nil},
	"BONNYREAD_LIBRARY_DIR":                {"", false, noFile, "Initial movie library directory.", nil},
	"BONNYREAD_LOCAL_ENDPOINT":             {"", false, noFile, "Local pairing socket or pipe. Use default for the OS default endpoint.", nil},
	"BONNYREAD_LOCAL_PAIRING_PRINCIPALS":   {"", false, noFile, "Comma-separated OS principals granted local pairing access.", nil},
	"BONNYREAD_LOG_FILE":                   {"", false, noFile, "Optional additional process log file.", nil},
	"BONNYREAD_LOG_FORMAT":                 {"", false, noFile, "Log format. Empty selects text on a terminal and JSON otherwise.", validateEnum("text", "json")},
	"BONNYREAD_LOG_LEVEL":                  {"info", false, noFile, "Minimum log level.", validateEnum("debug", "info", "warn", "error")},
	"BONNYREAD_MIGRATE":                    {"auto", false, noFile, "Startup database migrations (auto or off).", validateEnum("auto", "off")},
	"BONNYREAD_NODE_ID":                    {"", false, noFile, "Stable node ID. Empty derives an ID from the host or uses the local fallback.", nil},
	"BONNYREAD_NZBFAST_KEY":                {"", true, optionalFile, "Bootstrap NZBFast API key.", nil},
	"BONNYREAD_NZBFAST_REMOVE_COMPLETED":   {"true", false, noFile, "Remove NZBFast data after successful import.", validateBool},
	"BONNYREAD_NZBFAST_REMOVE_FAILED":      {"true", false, noFile, "Remove NZBFast data after failure.", validateBool},
	"BONNYREAD_NZBFAST_URL":                {"", false, noFile, "Bootstrap NZBFast URL.", nil},
	"BONNYREAD_OIDC_SEED":                  {"", true, noFile, "JSON array of OIDC providers to seed. Set clientSecretFile for each provider that needs a secret.", nil},
	"BONNYREAD_PLUGINS_ALLOW":              {"signed", false, noFile, "Third-party plug-in trust ceiling (none, signed or any).", validateEnum("none", "signed", "any")},
	"BONNYREAD_PLUGINS_MAX_MEMORY_MIB":     {"256", false, noFile, "Maximum plug-in memory request in MiB.", validateInt(1, 256)},
	"BONNYREAD_PPROF":                      {"false", false, noFile, "Enable authenticated debug profiles on the admin listener.", validateBool},
	"BONNYREAD_PROFILE_DEFAULTS":           {"true", false, noFile, "Load default profiles from the database.", validateBool},
	"BONNYREAD_RADARR_PREVIEW_KEY":         {"", true, optionalFile, "Radarr settings preview API key.", nil},
	"BONNYREAD_RADARR_PREVIEW_ORIGIN":      {"", false, noFile, "Radarr settings preview origin.", nil},
	"BONNYREAD_READINESS_DRAIN":            {"0s", false, noFile, "Time spent unready before shutdown. Helm sets 5s.", validateDuration(0)},
	"BONNYREAD_ROLES":                      {"api,worker", false, noFile, "Comma-separated node roles.", nil},
	"BONNYREAD_SETUP_URL_LOG":              {"false", false, noFile, "Log the setup URL before the first Owner exists. The image enables this.", validateBool},
	"BONNYREAD_SHUTDOWN_GRACE":             {"", false, noFile, "Time for running jobs after the readiness drain, followed by a fixed closing budget. Defaults to 25s (20s for the Windows service). Helm sets 17s. Zero skips the wait.", validateDuration(0)},
	"BONNYREAD_SONARR_PREVIEW_KEY":         {"", true, optionalFile, "Sonarr settings preview API key.", nil},
	"BONNYREAD_SONARR_PREVIEW_ORIGIN":      {"", false, noFile, "Sonarr settings preview origin.", nil},
	"BONNYREAD_STATE_DIR":                  {"", false, noFile, "Node-local state directory. Empty uses state under the data directory.", nil},
	"BONNYREAD_TLS_CERT_FILE":              {"", false, noFile, "TLS certificate path for files mode.", nil},
	"BONNYREAD_TLS_KEY_FILE":               {"", true, noFile, "TLS private key path for files mode.", nil},
	"BONNYREAD_TLS_MODE":                   {"", false, noFile, "Main listener TLS mode. Empty starts with TLS off and allows the desktop LAN toggle.", validateEnum("off", "self-signed", "files")},
	"BONNYREAD_TMDB_ORIGIN":                {"", false, noFile, "Override the TMDb service origin for fixtures.", nil},
	"BONNYREAD_TRUSTED_PROXIES":            {"", false, noFile, "CIDRs and IPs allowed to supply forwarded headers.", nil},
	"BONNYREAD_TVDB_ORIGIN":                {"", false, noFile, "Override the TVDB service origin for fixtures.", nil},
	"BONNYREAD_TV_LIBRARY_DIR":             {"", false, noFile, "Initial TV library directory.", nil},
}

var renamedBootstrapKeys = map[string]string{
	"BONNYREAD_LISTEN":              "BONNYREAD_HTTP_ADDR",
	"BONNYREAD_PUBLIC_ORIGIN":       "BONNYREAD_BASE_URL",
	"BASE_URL":                      "BONNYREAD_BASE_URL",
	"ADMIN_ADDR":                    "BONNYREAD_ADMIN_ADDR",
	"ALLOW_SCRIPTS":                 "BONNYREAD_ALLOW_SCRIPTS",
	"BOOTSTRAP_OWNER_OIDC_GROUP":    "BONNYREAD_BOOTSTRAP_OWNER_OIDC_GROUP",
	"BOOTSTRAP_OWNER_USERNAME":      "BONNYREAD_BOOTSTRAP_OWNER_USERNAME",
	"BOOTSTRAP_OWNER_PASSWORD_FILE": "BONNYREAD_BOOTSTRAP_OWNER_PASSWORD_FILE",
	"DB_LISTEN_DSN":                 "BONNYREAD_DB_LISTEN_DSN",
	"DB_LISTEN_DSN_FILE":            "BONNYREAD_DB_LISTEN_DSN_FILE",
	"LOCAL_ENDPOINT":                "BONNYREAD_LOCAL_ENDPOINT",
	"LOCAL_PAIRING_PRINCIPALS":      "BONNYREAD_LOCAL_PAIRING_PRINCIPALS",
	"MIGRATE":                       "BONNYREAD_MIGRATE",
	"OIDC_SEED":                     "BONNYREAD_OIDC_SEED",
	"PLUGINS_ALLOW":                 "BONNYREAD_PLUGINS_ALLOW",
	"PLUGINS_MAX_MEMORY_MIB":        "BONNYREAD_PLUGINS_MAX_MEMORY_MIB",
	"PPROF":                         "BONNYREAD_PPROF",
	"READINESS_DRAIN":               "BONNYREAD_READINESS_DRAIN",
	"SHUTDOWN_GRACE":                "BONNYREAD_SHUTDOWN_GRACE",
	"SETUP_URL_LOG":                 "BONNYREAD_SETUP_URL_LOG",
	"TLS_CERT_FILE":                 "BONNYREAD_TLS_CERT_FILE",
	"TLS_KEY_FILE":                  "BONNYREAD_TLS_KEY_FILE",
	"TLS_MODE":                      "BONNYREAD_TLS_MODE",
	"TRUSTED_PROXIES":               "BONNYREAD_TRUSTED_PROXIES",
}

// These names belong to tooling or to the environment of a child process.
var toolingKeys = strings.Fields(`
BONNYREAD_BASE_PATH__ BONNYREAD_CARDIGANN_ARCHIVE BONNYREAD_CARDIGANN_REPORT_DIR
BONNYREAD_CARDIGANN_VERIFIED_DIR BONNYREAD_CHECK_GO_TIMEOUT BONNYREAD_CLUSTER_TEST_DSN BONNYREAD_CLUSTER_TEST_NODE
BONNYREAD_CONFORMANCE_CRASH_DIR BONNYREAD_DEV_POSTGRES_PORT BONNYREAD_DICTIONARRY_DIR
BONNYREAD_E2E_BONNYREAD BONNYREAD_E2E_FIXTURE BONNYREAD_E2E_KEEP BONNYREAD_E2E_SKIP_INSTALL
BONNYREAD_EVENT_FILE BONNYREAD_EVENT_ID BONNYREAD_EVENT_TYPE
BONNYREAD_FIXTURE_INDEXER_KEY BONNYREAD_FIXTURE_NNTP_PASSWORD BONNYREAD_FIXTURE_NNTP_USER
BONNYREAD_FUZZ_TIME BONNYREAD_IMAGE_DIGEST BONNYREAD_IMPORT_TEST_CHILD_CONFIG
BONNYREAD_PAIRING_FIXTURE BONNYREAD_PCD_LIVE BONNYREAD_RADARR_EXPORT
BONNYREAD_REQUIRE_PROJECT_KEYS BONNYREAD_RESTRUCTURE_SNAPSHOT BONNYREAD_SCRIPT_TEST_PRIVATE
BONNYREAD_SERVICE_BINARY BONNYREAD_SMOKE_KEPT BONNYREAD_SONARR_EXPORT BONNYREAD_SONARR_NAMING_CASES
BONNYREAD_TEST_ADMIN_STDOUT_HELPER BONNYREAD_TEST_STDOUT_HELPER BONNYREAD_TEST_SHUTDOWN_CHILD
BONNYREAD_TEST_CROSS_DEVICE_DIR BONNYREAD_TEST_POSTGRES_DSN BONNYREAD_TEST_PROCESS_REPLAY
BONNYREAD_TEST_TRANSMISSION_DIR BONNYREAD_TEST_TRANSMISSION_SECRET BONNYREAD_TEST_TRANSMISSION_SEED_HOST
BONNYREAD_TEST_TRANSMISSION_URL BONNYREAD_TEST_TRANSMISSION_USER BONNYREAD_TEST_WINDOWS_STATE_LOCK_DIR
BONNYREAD_TMDB_API_KEY BONNYREAD_TMDB_LIVE BONNYREAD_TVDB_API_KEY BONNYREAD_TVDB_LIVE
BONNYREAD_TS_EXIT_NODE BONNYREAD_TS_HOSTNAME BONNYREAD_TS_LOGIN_SERVER BONNYREAD_TS_TAGS
BONNYREAD_TV_RESTART_TEST_CHILD_KILL BONNYREAD_TV_RESTART_TEST_CHILD_ROOT BONNYREAD_WEB_BUILD_BASE
`)

func bootstrapNames() []string {
	names := slices.Sorted(maps.Keys(bootstrapKeys))
	for name, key := range bootstrapKeys {
		if key.file != noFile {
			names = append(names, name+"_FILE")
		}
	}
	slices.Sort(names)
	return names
}

func reportBootstrapNames(environ []string, log *slog.Logger) error {
	known := bootstrapNames()
	var errs []error
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		if replacement, renamed := renamedBootstrapKeys[name]; renamed {
			errs = append(errs, fmt.Errorf("%s was renamed to %s", name, replacement))
			continue
		}
		if !strings.HasPrefix(name, "BONNYREAD_") || slices.Contains(known, name) || slices.Contains(toolingKeys, name) {
			continue
		}
		var best string
		limit := 3
		for _, candidate := range known {
			if distance := nameDistance(name, candidate); distance < limit {
				best, limit = candidate, distance
			}
		}
		// A configured log level must not hide a startup diagnostic.
		warning := slog.NewRecord(time.Now(), slog.LevelWarn, "Unknown bootstrap variable", 0)
		warning.AddAttrs(slog.String("name", name))
		if best != "" {
			warning.AddAttrs(slog.String("suggestion", best))
		}
		_ = log.Handler().Handle(context.Background(), warning)
	}
	return errors.Join(errs...)
}

// nameDistance is the edit distance between environment variable names.
func nameDistance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		diagonal := row[0]
		row[0] = i + 1
		for j := range len(b) {
			penalty := 0
			if a[i] != b[j] {
				penalty = 1
			}
			row[j+1], diagonal = min(row[j]+1, row[j+1]+1, diagonal+penalty), row[j+1]
		}
	}
	return row[len(b)]
}

type bootstrapSetting struct {
	value string
	file  string
}

func readBootstrap(name string, lookup func(string) (string, bool)) (bootstrapSetting, error) {
	key, ok := bootstrapKeys[name]
	if !ok {
		panic("undeclared bootstrap key: " + name)
	}
	value, supplied := lookup(name)
	if key.file != noFile {
		fileName := name + "_FILE"
		if file, fromFile := lookup(fileName); fromFile {
			if supplied {
				return bootstrapSetting{}, fmt.Errorf("set only one of %s and %s", name, fileName)
			}
			value, err := readSecretFile(fileName, file)
			metrics.Secrets.Add(value)
			return bootstrapSetting{value: value, file: file}, err
		}
	}
	if key.file == fileOnly && supplied {
		return bootstrapSetting{}, fmt.Errorf("set %s_FILE to supply %s", name, name)
	}
	if value == "" {
		value = key.defaultValue
	}
	if key.validate != nil && value != "" {
		if err := key.validate(value); err != nil {
			return bootstrapSetting{}, fmt.Errorf("%s %w", name, err)
		}
	}
	if key.secret && key.file != noFile {
		metrics.Secrets.Add(value)
	}
	return bootstrapSetting{value: value}, nil
}

func readSecretFile(name, path string) (string, error) {
	const limit = 4096
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("cannot read %s at %q", name, path)
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return "", fmt.Errorf("cannot read %s at %q", name, path)
	}
	if len(raw) > limit {
		return "", fmt.Errorf("%s at %q exceeds %d bytes", name, path, limit)
	}
	value := strings.TrimRight(string(raw), "\r\n")
	if value == "" {
		return "", fmt.Errorf("%s at %q is empty", name, path)
	}
	return value, nil
}

type bootstrapConfig map[string]bootstrapSetting

func loadBootstrap(lookup func(string) (string, bool)) (bootstrapConfig, error) {
	config := make(bootstrapConfig, len(bootstrapKeys))
	for _, name := range slices.Sorted(maps.Keys(bootstrapKeys)) {
		value, err := readBootstrap(name, lookup)
		if err != nil {
			return nil, err
		}
		config[name] = value
	}
	return config, nil
}

func (c bootstrapConfig) value(name string) string { return c[name].value }

func (c bootstrapConfig) integer(name string) int64 {
	value, _ := strconv.ParseInt(c.value(name), 10, 64)
	return value
}

func (c bootstrapConfig) duration(name string) time.Duration {
	value, _ := time.ParseDuration(c.value(name))
	return value
}

func (c bootstrapConfig) enabled(name string) bool {
	value, _ := strconv.ParseBool(c.value(name))
	return value
}

func (c bootstrapConfig) stateDir() string {
	return resolveStateDir(c.value("BONNYREAD_DATA_DIR"), c.value("BONNYREAD_STATE_DIR"))
}

func resolveStateDir(data, state string) string {
	if state != "" {
		return state
	}
	if data == defaultDataDir {
		return "./state"
	}
	return filepath.Join(data, "state")
}

// plainBootstrap is for subcommand settings whose values need no validation.
func plainBootstrap(name string) string {
	value, err := readBootstrap(name, os.LookupEnv)
	if err != nil {
		panic(err)
	}
	return value.value
}

func stateDirectory() string {
	return resolveStateDir(plainBootstrap("BONNYREAD_DATA_DIR"), plainBootstrap("BONNYREAD_STATE_DIR"))
}

func validateBool(value string) error {
	if _, err := strconv.ParseBool(value); err != nil {
		return errors.New("must be true or false")
	}
	return nil
}

func validateEnum(choices ...string) func(string) error {
	return func(value string) error {
		if !slices.Contains(choices, value) {
			return fmt.Errorf("must be one of %s", strings.Join(choices, ", "))
		}
		return nil
	}
}

func validateInt(minimum, maximum int64) func(string) error {
	return func(value string) error {
		if number, err := strconv.ParseInt(value, 10, 64); err != nil || number < minimum || number > maximum {
			return fmt.Errorf("must be an integer from %d to %d", minimum, maximum)
		}
		return nil
	}
}

func validateDuration(minimum time.Duration) func(string) error {
	return func(value string) error {
		if duration, err := time.ParseDuration(value); err != nil || duration < minimum {
			if minimum == 0 {
				return errors.New("must be a non-negative duration")
			}
			return errors.New("must be a positive duration")
		}
		return nil
	}
}

func validateAddress(value string) error {
	_, port, err := net.SplitHostPort(value)
	if err != nil || validateInt(1, 65535)(port) != nil {
		return errors.New("must be a host and numeric port from 1 to 65535")
	}
	return nil
}
