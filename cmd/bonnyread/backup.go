package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/backup"
	"github.com/gpdl49/bonnyread/internal/storage"
)

func runBackup(ctx context.Context, destination string) error {
	state, err := storage.Open(ctx, stateDirectory())
	if err != nil {
		return err
	}
	defer state.Close()
	createdAt := time.Now().UTC()
	if backup.IsLegacyRawDestination(destination) {
		return runLegacyRawBackup(ctx, state, destination)
	}
	schema, err := backup.CurrentSchemaVersion(ctx, state.DB)
	if err != nil {
		return err
	}
	meta := backup.Meta{
		AppVersion:    app.BuildVersion,
		SchemaVersion: schema,
		Node:          nodeID(),
		CreatedAt:     createdAt,
	}
	if err := backup.CreateManualPhysicalArchive(ctx, state.DB, destination, meta); err != nil {
		return err
	}
	path, err := backup.ResolveManualDestination(destination, meta.AppVersion, createdAt)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "wrote physical backup archive %s\n", path)
	return nil
}

func runLegacyRawBackup(ctx context.Context, state *storage.SQLite, destination string) error {
	destination, err := filepath.Abs(destination)
	if err != nil {
		return err
	}
	if err := state.Backup(ctx, destination); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "wrote raw SQLite snapshot %s (legacy first-live format; archive backups use .tar.zst)\n", destination)
	return nil
}

func nodeID() string {
	if value := os.Getenv("BONNYREAD_NODE_ID"); value != "" {
		return value
	}
	hostname, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return hostname
}
