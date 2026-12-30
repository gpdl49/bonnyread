// Command bonnyread runs the single-replica first-live movie workflow.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/google/uuid"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/platform/lan"
	"github.com/gpdl49/bonnyread/internal/platform/localpeer"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/node"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/telemetry"
	"github.com/gpdl49/bonnyread/web"
)

func main() {
	configureLogging(os.Args[1:])
	ctx, stop := terminationContext()
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		slog.Error("Bonnyread stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	return runWithShutdownGrace(ctx, args, defaultShutdownGrace)
}

func runWithShutdownGrace(ctx context.Context, args []string, defaultGrace time.Duration) error {
	adoptionRoots := filepath.SplitList(os.Getenv("BONNYREAD_ADOPTION_ROOTS"))
	if len(args) > 0 {
		switch args[0] {
		case "db":
			return runDatabaseCommand(ctx, args[1:], adoptionRoots, os.Stderr)
		case "migrate":
			return runMigration(ctx, args[1:])
		case "healthcheck":
			return runHealthcheck(ctx, args[1:])
		case "setup-url":
			return runSetupURL(ctx, args[1:], os.Stdout)
		case "service":
			return runServiceCommand(ctx, args[1:], os.Stdout)
		case "admin":
			return runAdminCommand(ctx, args[1:], os.Stdout, os.Stderr)
		case "firewall":
			return runFirewallCommand(args[1:], os.Stdout)
		}
		return runBackupCommand(ctx, args, adoptionRoots)
	}

	var watchdog *time.Timer
	var closingDeadline time.Time
	defer func() {
		if watchdog != nil {
			watchdog.Stop()
		}
	}()
	shutdownTracing, err := telemetry.Configure(ctx)
	if err != nil {
		return err
	}
	defer func() {
		deadline := time.Now().Add(5 * time.Second)
		if !closingDeadline.IsZero() && closingDeadline.Before(deadline) {
			deadline = closingDeadline
		}
		shutdown, cancel := context.WithDeadline(context.Background(), deadline)
		defer cancel()
		if shutdownTracing(shutdown) != nil {
			slog.Warn("Could not flush OpenTelemetry traces")
		}
	}()

	publicOrigin := environment("BONNYREAD_PUBLIC_ORIGIN", "http://127.0.0.1:7979")
	listen := listenAddress()
	base, err := basePath(os.Getenv("BASE_URL"))
	if err != nil {
		return err
	}
	indexerKey, err := optionalSecret("BONNYREAD_INDEXER_KEY_FILE")
	if err != nil {
		return err
	}
	nzbKey, err := optionalSecret("BONNYREAD_NZBFAST_KEY_FILE")
	if err != nil {
		return err
	}
	radarrPreview, err := readSettingsPreviewSource("RADARR")
	if err != nil {
		return err
	}
	sonarrPreview, err := readSettingsPreviewSource("SONARR")
	if err != nil {
		return err
	}
	backupMaxAge, err := optionalDuration("BONNYREAD_BACKUP_MAX_AGE")
	if err != nil {
		return err
	}
	database, err := databaseConfig()
	if err != nil {
		return err
	}
	if database, err = deployConfig(database); err != nil {
		return err
	}
	adminAddress := bootstrapValue("ADMIN_ADDR")
	enablePprof, err := pprofEnabled()
	if err != nil {
		return err
	}
	tlsMode := bootstrapValue("TLS_MODE")
	localEndpoint, pairingPrincipals, err := localPairingConfig()
	if err != nil {
		return err
	}
	blackholeOwner, err := blackholeOwnerConfig()
	if err != nil {
		return err
	}
	config := app.Config{
		Database: database, LocalPairing: localEndpoint != "",
		RadarrPreview: radarrPreview, SonarrPreview: sonarrPreview,
		StateDir: stateDirectory(), DownloadDir: os.Getenv("BONNYREAD_DOWNLOAD_DIR"), LibraryDir: os.Getenv("BONNYREAD_LIBRARY_DIR"),
		TVLibraryDir:  os.Getenv("BONNYREAD_TV_LIBRARY_DIR"),
		AdoptionRoots: adoptionRoots,
		IndexerOrigin: os.Getenv("BONNYREAD_INDEXER_URL"), IndexerKey: indexerKey,
		NZBFastOrigin: os.Getenv("BONNYREAD_NZBFAST_URL"), NZBFastKey: nzbKey,
		OwnerName: os.Getenv("BOOTSTRAP_OWNER_USERNAME"), OwnerPasswordFile: os.Getenv("BOOTSTRAP_OWNER_PASSWORD_FILE"),
		BlackholeOwner: blackholeOwner,
		NodeID:         nodeID(), BackupDir: os.Getenv("BONNYREAD_BACKUP_DIR"), BackupMaxAge: backupMaxAge,
		ListenAddress: listen, PublicOrigin: publicOrigin, MountPath: base,
		// Test-only: points the TVDB client at a fake (the e2e suite).
		TVDBOrigin: os.Getenv("BONNYREAD_TVDB_ORIGIN"),
		TMDbOrigin: os.Getenv("BONNYREAD_TMDB_ORIGIN"),
	}
	if database.IsPostgres() {
		config.NodeID = os.Getenv("BONNYREAD_NODE_ID")
	}
	// The container image and headless packages set SETUP_URL_LOG=true
	// (API-100, DEP-061); it defaults to false.
	if value := os.Getenv("SETUP_URL_LOG"); value != "" {
		show, err := strconv.ParseBool(value)
		if err != nil {
			return errors.New("SETUP_URL_LOG must be true or false")
		}
		config.SetupURLLog = show
	}
	if config.Roles, err = node.ParseRoles(os.Getenv("BONNYREAD_ROLES")); err != nil {
		return fmt.Errorf("BONNYREAD_ROLES: %w", err)
	}
	// API-101 and DEP-064: unattended first Owner through OIDC, and
	// providers seeded at first start. Seed secrets come from files.
	config.BootstrapOwnerOIDCGroup = os.Getenv("BOOTSTRAP_OWNER_OIDC_GROUP")
	proxies, err := identity.ParseTrustedProxies(os.Getenv("TRUSTED_PROXIES"))
	if err != nil {
		return err
	}
	config.TrustedProxies = proxies
	if value := os.Getenv("OIDC_SEED"); value != "" {
		seeds, err := httpapi.ParseOIDCSeed(value, os.ReadFile)
		if err != nil {
			return err
		}
		config.OIDCSeed = seeds
	}
	drain, err := shutdownDuration("READINESS_DRAIN", 0)
	if err != nil {
		return err
	}
	grace, err := shutdownDuration("SHUTDOWN_GRACE", defaultGrace)
	if err != nil {
		return err
	}
	// DLD-104: NZBFast items are removed after an import or a failure unless
	// turned off.
	for name, keep := range map[string]*bool{
		"BONNYREAD_NZBFAST_REMOVE_COMPLETED": &config.NZBFastKeepCompleted,
		"BONNYREAD_NZBFAST_REMOVE_FAILED":    &config.NZBFastKeepFailed,
	} {
		if value := os.Getenv(name); value != "" {
			remove, err := strconv.ParseBool(value)
			if err != nil {
				return fmt.Errorf("%s must be true or false", name)
			}
			*keep = !remove
		}
	}
	config.ProfileDatabaseDefaults = true
	if value := os.Getenv("BONNYREAD_PROFILE_DEFAULTS"); value != "" {
		enabled, err := strconv.ParseBool(value)
		if err != nil {
			return errors.New("BONNYREAD_PROFILE_DEFAULTS must be true or false")
		}
		config.ProfileDatabaseDefaults = enabled
	}
	if value := os.Getenv("ALLOW_SCRIPTS"); value != "" {
		allow, err := strconv.ParseBool(value)
		if err != nil {
			return errors.New("ALLOW_SCRIPTS must be true or false")
		}
		config.DisableScripts = !allow
	}
	config.PluginsAllow = os.Getenv("PLUGINS_ALLOW")
	if value := os.Getenv("PLUGINS_MAX_MEMORY_MIB"); value != "" {
		mib, err := strconv.ParseUint(value, 10, 32)
		if err != nil || mib == 0 || mib > 256 {
			return errors.New("PLUGINS_MAX_MEMORY_MIB must be 1 to 256")
		}
		config.PluginMaxMemoryMiB = uint32(mib)
	}
	if err := configureBackups(&config); err != nil {
		return err
	}
	if value := os.Getenv("BONNYREAD_AUDIT_RETENTION_DAYS"); value != "" {
		days, err := strconv.Atoi(value)
		if err != nil {
			return errors.New("BONNYREAD_AUDIT_RETENTION_DAYS must be a whole number of days")
		}
		config.AuditRetentionDays = days
	}
	if database.MigrationsOff() {
		if err := waitForSchema(ctx, database, config.StateDir, listen, adminAddress); err != nil {
			return err
		}
	}
	setup, cancelSetup := context.WithTimeout(ctx, 25*time.Second)
	core, err := app.Open(setup, config)
	cancelSetup()
	if err != nil {
		return err
	}
	shutdownOwnsCore, coreStarted := false, false
	defer func() {
		if !shutdownOwnsCore {
			if coreStarted {
				stop, cancel := context.WithTimeout(context.Background(), shutdownClosingBudget)
				defer cancel()
				_ = core.Stop(stop)
			}
			_ = core.Close()
		}
	}()
	api, err := newAPI(core, publicOrigin)
	if err != nil {
		return err
	}
	browser, err := web.Handler(base)
	if err != nil {
		return err
	}
	surface := http.NewServeMux()
	apiStreams, endStreams := shutdownStreams(api)
	surface.Handle("/api/v1/", apiStreams)
	surface.Handle("/metrics", api)
	surface.Handle("/metrics/cluster", api)
	surface.Handle("/livez", api)
	surface.Handle("/readyz", api)
	surface.Handle("/", browser)
	var handler http.Handler = surface
	if base != "" {
		mux := http.NewServeMux()
		mux.Handle("/livez", api)
		mux.Handle("/readyz", api)
		mux.Handle(base+"/", http.StripPrefix(base, httpapi.AtMount(surface, base)))
		handler = mux
	}
	var listeners []func(context.Context) error
	var local *localpeer.Endpoint
	if localEndpoint != "" {
		local, err = openLocalPairing(localEndpoint, config.StateDir, pairingPrincipals, core)
		if err != nil {
			return err
		}
		defer func() {
			if !shutdownOwnsCore {
				_ = local.Close()
			}
		}()
		listeners = append(listeners, func(context.Context) error { return local.Close() })
	}
	coreStarted = true
	// River's start context owns its workers. Shutdown stops fetching first,
	// then cancels those workers when their grace expires.
	if err := core.Start(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	var localDone <-chan error
	if local != nil {
		result := make(chan error, 1)
		localDone = result
		go func() { result <- local.Serve() }()
	}
	listener, err := lan.New(lan.Config{
		Address: listen, Handler: handler, DataDir: dataDirectory(),
		TLSMode: tlsMode, CertFile: bootstrapValue("TLS_CERT_FILE"), KeyFile: bootstrapValue("TLS_KEY_FILE"),
		Toggleable:  core.LANToggleable(tlsMode),
		LoopbackURL: strings.TrimRight(publicOrigin, "/") + base, BasePath: base,
		ServerID: core.ServerID(), APIVersion: app.BuildVersion,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
	})
	if err != nil {
		return err
	}
	core.AttachLAN(listener)
	if err := listener.Start(); err != nil {
		return err
	}
	defer func() {
		if !shutdownOwnsCore {
			_ = listener.Close()
		}
	}()
	listeners = append(listeners, func(context.Context) error { return listener.Close() })
	done := make(chan error, 2)
	go func() {
		if err, ok := <-listener.Errors(); ok {
			done <- err
		}
	}()
	if adminAddress != "" {
		admin := &http.Server{
			Addr: adminAddress, Handler: adminHandler(api, core, enablePprof), ErrorLog: httpErrorLogger(),
			ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second,
		}
		listeners = append(listeners, func(ctx context.Context) error {
			if err := admin.Shutdown(ctx); err != nil {
				return admin.Close()
			}
			return nil
		})
		go func() {
			if err := admin.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				done <- fmt.Errorf("admin listener: %w", err)
			}
		}()
		slog.Info("Admin listener ready", "address", adminAddress, "pprof", enablePprof)
	}
	slog.Info("Bonnyread ready", "address", listener.Address(), "lan_access", listener.Enabled())
	var serveErr error
	select {
	case serveErr = <-done:
	case serveErr = <-localDone:
	case <-ctx.Done():
	}
	now := time.Now()
	drainUntil := now.Add(drain)
	workUntil := drainUntil.Add(grace)
	closingDeadline = workUntil.Add(shutdownClosingBudget)
	// Also bounds file I/O, database close and trace export if a dependency
	// does not return in time. OS exit leaves the recovery marker intact
	// whenever database cleanup could not be completed.
	watchdog = time.AfterFunc(time.Until(closingDeadline), func() { os.Exit(1) })
	shutdown, cancel := context.WithDeadline(context.Background(), closingDeadline)
	defer cancel()
	shutdownOwnsCore = true
	return errors.Join(serveErr, core.Shutdown(shutdown, drainUntil, workUntil, func(ctx context.Context) error {
		return closeListeners(ctx, endStreams, listeners...)
	}))
}

func databaseConfig() (store.DatabaseConfig, error) {
	dsn := os.Getenv("BONNYREAD_DB_DSN")
	if os.Getenv("BONNYREAD_DB_DSN_FILE") != "" {
		if dsn != "" {
			return store.DatabaseConfig{}, errors.New("set only one of BONNYREAD_DB_DSN and BONNYREAD_DB_DSN_FILE")
		}
		var err error
		dsn, err = readSecret("BONNYREAD_DB_DSN_FILE")
		if err != nil {
			return store.DatabaseConfig{}, err
		}
		if dsn == "" {
			return store.DatabaseConfig{}, errors.New("BONNYREAD_DB_DSN_FILE is empty")
		}
	}
	metrics.Secrets.Add(dsn)
	return store.ParseDatabaseConfig(dsn)
}

// stateDirectory is BONNYREAD_STATE_DIR, else <BONNYREAD_DATA_DIR>/state
// (DEP-061), else ./state.
func stateDirectory() string {
	if data := os.Getenv("BONNYREAD_DATA_DIR"); data != "" {
		return environment("BONNYREAD_STATE_DIR", filepath.Join(data, "state"))
	}
	return environment("BONNYREAD_STATE_DIR", "./state")
}

// dataDirectory is BONNYREAD_DATA_DIR (DEP-061), else the working
// directory. It holds tls/ and the LAN access state (DEP-003, DEP-013).
func dataDirectory() string {
	return environment("BONNYREAD_DATA_DIR", ".")
}

func listenAddress() string {
	return environment("BONNYREAD_LISTEN", "127.0.0.1:7979")
}

// optionalDuration reads a Go duration such as "192h"; unset means zero.
func optionalDuration(name string) (time.Duration, error) {
	value := os.Getenv(name)
	if value == "" {
		return 0, nil
	}
	duration, err := time.ParseDuration(value)
	if err != nil || duration <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration such as 192h", name)
	}
	return duration, nil
}

func environment(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// optionalSecret reads a key file that a fresh install may not have yet.
func optionalSecret(name string) (string, error) {
	if os.Getenv(name) == "" {
		return "", nil
	}
	return readSecret(name)
}

func readSecret(name string) (string, error) {
	target := os.Getenv(name)
	value, err := os.ReadFile(target)
	if err != nil || len(value) == 0 || len(value) > 4096 {
		return "", fmt.Errorf("cannot read %s", name)
	}
	secret := strings.TrimRight(string(value), "\r\n")
	metrics.Secrets.Add(secret)
	return secret, nil
}

func basePath(raw string) (string, error) {
	if raw == "" || raw == "/" {
		return "", nil
	}
	base := strings.TrimSuffix(raw, "/")
	if !strings.HasPrefix(base, "/") || path.Clean(base) != base || strings.HasPrefix(base, "//") {
		return "", errors.New("BASE_URL must be a normalized path")
	}
	for _, segment := range strings.Split(strings.TrimPrefix(base, "/"), "/") {
		if url.PathEscape(segment) != segment || strings.ContainsAny(segment, "\"'<>;&:?#") {
			return "", errors.New("BASE_URL contains an unsupported character")
		}
	}
	return base, nil
}

// blackholeOwnerConfig reads this node's torrent blackhole identity. Both
// variables are UUIDs provisioned for this node and its local filesystem;
// neither may be copied to another node.
func blackholeOwnerConfig() (store.BlackholeOwner, error) {
	node, namespace := os.Getenv("BONNYREAD_BLACKHOLE_NODE_ID"), os.Getenv("BONNYREAD_BLACKHOLE_NAMESPACE_ID")
	if node == "" && namespace == "" {
		return store.BlackholeOwner{}, nil
	}
	nodeID, err := uuid.Parse(node)
	if err != nil || nodeID == uuid.Nil {
		return store.BlackholeOwner{}, errors.New("BONNYREAD_BLACKHOLE_NODE_ID must be a UUID")
	}
	namespaceID, err := uuid.Parse(namespace)
	if err != nil || namespaceID == uuid.Nil || namespaceID == nodeID {
		return store.BlackholeOwner{}, errors.New("BONNYREAD_BLACKHOLE_NAMESPACE_ID must be a different UUID")
	}
	return store.BlackholeOwner{Node: nodeID, Namespace: namespaceID}, nil
}
