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
	"strings"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/platform/lan"
	"github.com/gpdl49/bonnyread/internal/platform/localpeer"
	"github.com/gpdl49/bonnyread/internal/platform/telemetry"
	"github.com/gpdl49/bonnyread/web"
)

func main() {
	args := os.Args[1:]
	if !isServiceRun(args) {
		closeLogging, err := configureLogging(args)
		if err != nil {
			slog.Error("Bonnyread stopped", "error", err)
			os.Exit(1)
		}
		defer closeLogging()
	}
	ctx, stop := terminationContext()
	defer stop()
	if err := run(ctx, args); err != nil {
		slog.Error("Bonnyread stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	return runWithShutdownGrace(ctx, args, defaultShutdownGrace)
}

func runWithShutdownGrace(ctx context.Context, args []string, defaultGrace time.Duration) error {
	if isServiceRun(args) {
		return runServiceCommand(ctx, args[1:], os.Stdout)
	}
	if err := reportBootstrapNames(os.Environ(), slog.Default()); err != nil {
		return err
	}
	adoptionRoots := filepath.SplitList(plainBootstrap("BONNYREAD_ADOPTION_ROOTS"))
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

	cfg, err := loadBootstrap(os.LookupEnv)
	if err != nil {
		return err
	}
	config, err := serverConfig(cfg, adoptionRoots)
	if err != nil {
		return err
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

	listen, publicOrigin, base := config.ListenAddress, config.PublicOrigin, config.MountPath
	adminAddress := cfg.value("BONNYREAD_ADMIN_ADDR")
	enablePprof := cfg.enabled("BONNYREAD_PPROF")
	tlsMode := cfg.value("BONNYREAD_TLS_MODE")
	localEndpoint, pairingPrincipals, err := localPairingConfig(cfg)
	if err != nil {
		return err
	}
	database := config.Database
	drain := cfg.duration("BONNYREAD_READINESS_DRAIN")
	grace := cfg.shutdownGrace(defaultGrace)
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
		Address: listen, Handler: handler, DataDir: cfg.value("BONNYREAD_DATA_DIR"),
		TLSMode: tlsMode, CertFile: cfg.value("BONNYREAD_TLS_CERT_FILE"), KeyFile: cfg.value("BONNYREAD_TLS_KEY_FILE"),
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

func basePath(raw string) (string, error) {
	if raw == "" || raw == "/" {
		return "", nil
	}
	base := strings.TrimSuffix(raw, "/")
	if !strings.HasPrefix(base, "/") || path.Clean(base) != base || strings.HasPrefix(base, "//") {
		return "", errors.New("must have a normalized URL path")
	}
	for _, segment := range strings.Split(strings.TrimPrefix(base, "/"), "/") {
		if url.PathEscape(segment) != segment || strings.ContainsAny(segment, "\"'<>;&:?#") {
			return "", errors.New("contains an unsupported path character")
		}
	}
	return base, nil
}
