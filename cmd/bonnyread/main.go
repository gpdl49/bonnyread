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
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/platform/lan"
	"github.com/gpdl49/bonnyread/internal/platform/localpeer"
	"github.com/gpdl49/bonnyread/internal/platform/telemetry"
	"github.com/gpdl49/bonnyread/web"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		slog.Error("Bonnyread stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 2 && args[0] == "service" && args[1] == "run" {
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
	return runServer(ctx, cfg, adoptionRoots)
}

func runServer(ctx context.Context, cfg bootstrapConfig, adoptionRoots []string) error {
	closeLogging, err := configureLogging(cfg)
	if err != nil {
		return err
	}
	defer closeLogging()

	shutdownTracing, err := telemetry.Configure(ctx)
	if err != nil {
		return err
	}
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if shutdownTracing(shutdown) != nil {
			slog.Warn("Could not flush OpenTelemetry traces")
		}
	}()

	config, err := serverConfig(cfg, adoptionRoots)
	if err != nil {
		return err
	}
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
	grace := cfg.duration("BONNYREAD_SHUTDOWN_GRACE")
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
	defer core.Close()
	api, err := newAPI(core, publicOrigin)
	if err != nil {
		return err
	}
	browser, err := web.Handler(base)
	if err != nil {
		return err
	}
	surface := http.NewServeMux()
	surface.Handle("/api/v1/", api)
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
	var local *localpeer.Endpoint
	if localEndpoint != "" {
		local, err = openLocalPairing(localEndpoint, config.StateDir, pairingPrincipals, core)
		if err != nil {
			return err
		}
		defer local.Close()
	}
	if err := core.Start(ctx); err != nil {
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
	defer listener.Close()
	done := make(chan error, 2)
	go func() {
		if err, ok := <-listener.Errors(); ok {
			done <- err
		}
	}()
	if adminAddress != "" {
		admin := &http.Server{
			Addr: adminAddress, Handler: adminHandler(api, core, enablePprof),
			ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second,
		}
		defer admin.Close()
		go func() {
			if err := admin.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				done <- fmt.Errorf("admin listener: %w", err)
			}
		}()
		slog.Info("Admin listener ready", "address", adminAddress, "pprof", enablePprof)
	}
	slog.Info("Bonnyread ready", "address", listener.Address(), "lan_access", listener.Enabled())
	select {
	case err := <-done:
		shutdown, cancel := context.WithTimeout(context.Background(), grace)
		defer cancel()
		return errors.Join(err, core.Stop(shutdown))
	case err := <-localDone:
		shutdown, cancel := context.WithTimeout(context.Background(), grace)
		defer cancel()
		return errors.Join(err, listener.Close(), core.Stop(shutdown))
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), grace)
		defer cancel()
		core.Drain()
		if drain > 0 {
			slog.Info("Draining before shutdown", "readiness_drain", drain)
			time.Sleep(drain)
		}
		// Closing client connections also releases live SSE handlers.
		return errors.Join(listener.Close(), core.Stop(shutdown))
	}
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
