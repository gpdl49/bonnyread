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
	"github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

const backupUsage = "usage: bonnyread backup DESTINATION | bonnyread backup restore --archive PATH"

// runBackupCommand dispatches the offline backup subcommands. Both take the
// state-directory writer lock, so they refuse to run beside the service.
func runBackupCommand(ctx context.Context, args, adoptionRoots []string) error {
	if len(args) < 2 || args[0] != "backup" {
		return errors.New(backupUsage)
	}
	database, err := databaseConfig()
	if err != nil {
		return err
	}
	if database.IsPostgres() {
		return store.ErrExternalBackup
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
	archive := flags.String("archive", "", "physical backup archive (.tar.zst or .tar.zst.age) to stage")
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
	passphrase, err := backupPassphrase()
	if err != nil {
		return err
	}
	staged, err := backup.StageRestore(ctx, backup.StageOptions{
		StateDir:       stateDirectory(),
		Archive:        *archive,
		Passphrase:     passphrase,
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

func binarySchemaVersions(ctx context.Context) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return store.SchemaVersions()
}

func runBackup(ctx context.Context, destination string) error {
	state, err := storage.Open(ctx, stateDirectory())
	if err != nil {
		return err
	}
	defer state.Close()
	createdAt := time.Now().UTC()
	passphrase, err := backupPassphrase()
	if err != nil {
		return err
	}
	if backup.IsLegacyRawDestination(destination) {
		if passphrase != "" {
			return errors.New("encrypted backups require a .tar.zst.age file or an existing directory")
		}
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
		Passphrase:    passphrase,
		CreatedAt:     createdAt,
	}
	path, err := backup.ResolvePhysicalDestination(destination, meta)
	if err != nil {
		return err
	}
	if err := backup.CreateManualPhysicalArchive(ctx, state.DB, path, meta); err != nil {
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
	return resolveNodeID(plainBootstrap("BONNYREAD_NODE_ID"))
}

func resolveNodeID(value string) string {
	if value != "" {
		return value
	}
	hostname, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return hostname
}
