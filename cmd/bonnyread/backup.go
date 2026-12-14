package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/backup"
	"github.com/gpdl49/bonnyread/internal/libraryadoption"
	"github.com/gpdl49/bonnyread/internal/storage"
	"github.com/gpdl49/bonnyread/internal/store"
)

const backupUsage = "usage: bonnyread backup DESTINATION | bonnyread backup restore --archive PATH"

// runBackupCommand dispatches the offline backup subcommands. Both take the
// state-directory writer lock, so they refuse to run beside the service.
func runBackupCommand(ctx context.Context, args, adoptionRoots []string) error {
	if len(args) < 2 || args[0] != "backup" {
		return errors.New(backupUsage)
	}
	if args[1] == "restore" {
		return runRestore(ctx, args[2:], os.Stderr)
	}
	if len(args) != 2 {
		return errors.New(backupUsage)
	}
	if backup.RestorePending(stateDirectory()) {
		return fmt.Errorf("%w: start Bonnyread to apply it, or remove %s to keep the current database",
			backup.ErrRestorePending, filepath.Join(stateDirectory(), backup.RestorePendingDir))
	}
	adoption, err := libraryadoption.Open(ctx, adoptionRoots, stateDirectory())
	if err != nil {
		return err
	}
	if err := adoption.CheckWrite(ctx, args[1]); err != nil {
		return err
	}
	return runBackup(ctx, args[1])
}

// runRestore validates a physical archive and stages it in
// <state>/restore-pending; the next service start swaps it in (PLT-112).
func runRestore(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("bonnyread backup restore", flag.ContinueOnError)
	flags.SetOutput(out)
	archive := flags.String("archive", "", "physical backup archive (.tar.zst) to stage")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *archive == "" || flags.NArg() != 0 {
		return errors.New("usage: bonnyread backup restore --archive PATH")
	}
	versions, err := binarySchemaVersions(ctx)
	if err != nil {
		return fmt.Errorf("read binary schema versions: %w", err)
	}
	staged, err := backup.StageRestore(ctx, backup.StageOptions{
		StateDir:       stateDirectory(),
		Archive:        *archive,
		SchemaVersions: versions,
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "staged restore in %s (schema %s, created %s on %s)\n",
		staged.Dir, staged.Manifest.SchemaVersion, staged.Manifest.CreatedAt.Format(time.RFC3339), staged.Manifest.Node)
	fmt.Fprintln(out, "start Bonnyread to apply it; the current database will be kept as pre-restore-<timestamp>.db in the state directory")
	return nil
}

// binarySchemaVersions lists the catalog migrations this binary ships by
// migrating a disposable database. See the PR's proposed store.SchemaVersions.
func binarySchemaVersions(ctx context.Context) ([]string, error) {
	directory, err := os.MkdirTemp("", "bonnyread-schema-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(directory)
	scratch, err := store.Open(ctx, directory)
	if err != nil {
		return nil, err
	}
	defer scratch.Close()
	rows, err := scratch.State.DB.QueryContext(ctx, "SELECT version FROM bonnyread_atlas_revisions ORDER BY version")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var versions []string
	for rows.Next() {
		var version string
		if err := rows.Scan(&version); err != nil {
			return nil, err
		}
		versions = append(versions, version)
	}
	return versions, rows.Err()
}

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
