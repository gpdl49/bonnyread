package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func databaseConfig() (store.DatabaseConfig, error) {
	setting, err := readBootstrap("BONNYREAD_DB_DSN", os.LookupEnv)
	if err != nil {
		return store.DatabaseConfig{}, err
	}
	database, err := parseDatabase(setting)
	if err != nil {
		return store.DatabaseConfig{}, err
	}
	max, err := readBootstrap("BONNYREAD_DB_MAX_CONNS", os.LookupEnv)
	if err != nil {
		return store.DatabaseConfig{}, err
	}
	return configureDatabase(database, bootstrapConfig{"BONNYREAD_DB_MAX_CONNS": max})
}

func adminDatabaseConfig() (store.DatabaseConfig, error) {
	cfg := make(bootstrapConfig)
	for _, name := range []string{"BONNYREAD_DB_DSN", "BONNYREAD_DB_MAX_CONNS", "BONNYREAD_DB_LISTEN_DSN", "BONNYREAD_MIGRATE"} {
		setting, err := readBootstrap(name, os.LookupEnv)
		if err != nil {
			return store.DatabaseConfig{}, err
		}
		cfg[name] = setting
	}
	database, err := parseDatabase(cfg["BONNYREAD_DB_DSN"])
	if err != nil {
		return store.DatabaseConfig{}, err
	}
	return configureDatabase(database, cfg)
}

func parseDatabase(setting bootstrapSetting) (store.DatabaseConfig, error) {
	database, err := store.ParseDatabaseConfig(setting.value)
	if err != nil {
		return store.DatabaseConfig{}, fmt.Errorf("invalid %s", setting.source("BONNYREAD_DB_DSN"))
	}
	return database, nil
}

func (setting bootstrapSetting) source(name string) string {
	if setting.file != "" {
		return name + "_FILE"
	}
	return name
}

func configureDatabase(database store.DatabaseConfig, cfg bootstrapConfig) (store.DatabaseConfig, error) {
	listen := cfg["BONNYREAD_DB_LISTEN_DSN"]
	var err error
	if database, err = database.WithListenDSN(listen.value); err != nil {
		return store.DatabaseConfig{}, fmt.Errorf("invalid %s: %w", listen.source("BONNYREAD_DB_LISTEN_DSN"), err)
	}
	database = database.WithMaxConns(int32(cfg.integer("BONNYREAD_DB_MAX_CONNS")))
	if cfg.value("BONNYREAD_MIGRATE") == "off" {
		database = database.WithoutMigrations()
	}
	return database, nil
}

// probeHandler answers probes before the core is open: /livez is 204 (the
// process is responsive) and everything else, including /readyz, is 503.
func probeHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Path == "/livez" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.Error(w, "The service is not ready.", http.StatusServiceUnavailable)
	})
}

// schemaPoll is how often a BONNYREAD_MIGRATE=off node rechecks the schema.
var schemaPoll = 5 * time.Second

// waitForSchema keeps a BONNYREAD_MIGRATE=off node live but not ready while migrations
// it needs are pending, logging the reason (DEP-092), until another process
// (the Helm migrate hook) applies them.
func waitForSchema(ctx context.Context, database store.DatabaseConfig, stateDir string, addresses ...string) error {
	reason, err := database.PendingMigrations(ctx, stateDir)
	if err != nil || reason == "" {
		return err
	}
	var servers []*http.Server
	for _, address := range addresses {
		if address == "" {
			continue
		}
		listener, err := net.Listen("tcp", address)
		if err != nil {
			closeServers(servers)
			return err
		}
		server := &http.Server{Handler: probeHandler(), ReadHeaderTimeout: 5 * time.Second, ErrorLog: httpErrorLogger()}
		servers = append(servers, server)
		go func() { _ = server.Serve(listener) }()
	}
	defer closeServers(servers)
	slog.Warn("Not ready: waiting for database migrations (BONNYREAD_MIGRATE=off)", "reason", reason)
	ticker := time.NewTicker(schemaPoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		next, err := database.PendingMigrations(ctx, stateDir)
		if err != nil {
			return err
		}
		if next == "" {
			slog.Info("Database migrations are in place")
			return nil
		}
		if next != reason {
			reason = next
			slog.Warn("Not ready: waiting for database migrations (BONNYREAD_MIGRATE=off)", "reason", reason)
		}
	}
}

func closeServers(servers []*http.Server) {
	for _, server := range servers {
		_ = server.Close()
	}
}

// adminHandler is the admin listener (DEP-011): per-node and cluster metrics
// (metrics:read, enforced by the API), probes, and /debug/pprof only with
// BONNYREAD_PPROF=true and a system:manage credential. It never serves the UI or
// /api/v1.
func adminHandler(api http.Handler, backend httpapi.Backend, enablePprof bool) http.Handler {
	mux := http.NewServeMux()
	for _, path := range []string{"/metrics", "/metrics/cluster", "/livez", "/readyz"} {
		mux.Handle("GET "+path, api)
	}
	if enablePprof {
		profiles := http.NewServeMux()
		profiles.HandleFunc("/debug/pprof/", pprof.Index)
		profiles.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
		profiles.HandleFunc("/debug/pprof/profile", pprof.Profile)
		profiles.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
		profiles.HandleFunc("/debug/pprof/trace", pprof.Trace)
		mux.Handle("/debug/pprof/", httpapi.RequirePermission(backend, "debugPprof", "system:manage", profiles))
	}
	return mux
}
