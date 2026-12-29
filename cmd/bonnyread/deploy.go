package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"strconv"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// bootstrapValue reads bootstrap key KEY from BONNYREAD_KEY, then the bare
// KEY that older deployments set (DEP-061).
func bootstrapValue(key string) string {
	if value := os.Getenv("BONNYREAD_" + key); value != "" {
		return value
	}
	return os.Getenv(key)
}

// bootstrapSecret reads KEY or KEY_FILE (trailing newlines trimmed); setting
// both is an error (DEP-061).
func bootstrapSecret(key string) (string, error) {
	value, file := bootstrapValue(key), bootstrapValue(key+"_FILE")
	switch {
	case value != "" && file != "":
		return "", fmt.Errorf("set only one of BONNYREAD_%s and BONNYREAD_%s_FILE", key, key)
	case file == "":
		return value, nil
	}
	raw, err := os.ReadFile(file)
	if err != nil || len(raw) == 0 || len(raw) > 4096 {
		return "", fmt.Errorf("cannot read BONNYREAD_%s_FILE", key)
	}
	for len(raw) > 0 && (raw[len(raw)-1] == '\n' || raw[len(raw)-1] == '\r') {
		raw = raw[:len(raw)-1]
	}
	return string(raw), nil
}

// deployConfig applies DB_LISTEN_DSN and MIGRATE to the database config.
func deployConfig(database store.DatabaseConfig) (store.DatabaseConfig, error) {
	listen, err := bootstrapSecret("DB_LISTEN_DSN")
	if err != nil {
		return store.DatabaseConfig{}, err
	}
	metrics.Secrets.Add(listen)
	if database, err = database.WithListenDSN(listen); err != nil {
		return store.DatabaseConfig{}, err
	}
	switch mode := bootstrapValue("MIGRATE"); mode {
	case "", "auto":
	case "off":
		database = database.WithoutMigrations()
	default:
		return store.DatabaseConfig{}, errors.New("MIGRATE must be auto or off")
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

// schemaPoll is how often a MIGRATE=off node rechecks the schema.
var schemaPoll = 5 * time.Second

// waitForSchema keeps a MIGRATE=off node live but not ready while migrations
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
		server := &http.Server{Handler: probeHandler(), ErrorLog: httpErrorLogger(), ReadHeaderTimeout: 5 * time.Second}
		servers = append(servers, server)
		go func() { _ = server.Serve(listener) }()
	}
	defer closeServers(servers)
	slog.Warn("Not ready: waiting for database migrations (MIGRATE=off)", "reason", reason)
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
			slog.Warn("Not ready: waiting for database migrations (MIGRATE=off)", "reason", reason)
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
// PPROF=true and a system:manage credential. It never serves the UI or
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

func pprofEnabled() (bool, error) {
	value := bootstrapValue("PPROF")
	if value == "" {
		return false, nil
	}
	enabled, err := strconv.ParseBool(value)
	if err != nil {
		return false, errors.New("PPROF must be true or false")
	}
	return enabled, nil
}
