package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

const dbBackupUsage = "usage: bonnyread db export [--directory DIR] [--sanitised] | bonnyread db import --archive PATH [--confirm-sanitised] | db copy --from sqlite:<path> --to postgres:<dsn>"

func backupPassphrase() (string, error) {
	const variable = "BONNYREAD_BACKUP_PASSPHRASE_FILE"
	if os.Getenv(variable) == "" {
		return "", nil
	}
	passphrase, err := readSecret(variable)
	if err == nil && passphrase == "" {
		return "", errors.New("BONNYREAD_BACKUP_PASSPHRASE_FILE must contain a passphrase")
	}
	return passphrase, err
}

func configureBackups(config *app.Config) error {
	var err error
	config.BackupInterval, err = optionalDuration("BONNYREAD_BACKUP_INTERVAL")
	if err != nil {
		return err
	}
	config.BackupPassphrase, err = backupPassphrase()
	if err != nil {
		return err
	}
	if raw := os.Getenv("BONNYREAD_BACKUP_IMPORT_MAX_BYTES"); raw != "" {
		const largestUpload = 1 << 40
		config.BackupUploadMaxBytes, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || config.BackupUploadMaxBytes <= 0 || config.BackupUploadMaxBytes > largestUpload {
			return errors.New("BONNYREAD_BACKUP_IMPORT_MAX_BYTES must be a positive byte count up to 1 TiB")
		}
	}
	return nil
}

func runDatabaseCommand(ctx context.Context, args, adoptionRoots []string, out io.Writer) error {
	if len(args) != 0 && args[0] == "copy" {
		return runDatabaseCopy(ctx, args[1:], out)
	}
	if len(args) == 0 || (args[0] != "export" && args[0] != "import") {
		return errors.New(dbBackupUsage)
	}
	database, err := databaseConfig()
	if err != nil {
		return err
	}
	if database.IsPostgres() && args[0] == "import" {
		return store.ErrExternalBackup
	}
	stateDir := stateDirectory()
	if !database.IsPostgres() && backup.RestorePending(stateDir) {
		return backup.ErrRestorePending
	}
	passphrase, err := backupPassphrase()
	if err != nil {
		return err
	}
	meta := backup.Meta{AppVersion: app.BuildVersion, Node: nodeID(), Passphrase: passphrase, CreatedAt: time.Now()}
	flags := flag.NewFlagSet("bonnyread db "+args[0], flag.ContinueOnError)
	flags.SetOutput(out)
	if args[0] == "export" {
		directory := flags.String("directory", environment("BONNYREAD_BACKUP_DIR", backup.BackupsDir(stateDir)), "directory for the logical archive")
		sanitised := flags.Bool("sanitised", false, "remove credentials from the logical export")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return errors.New(dbBackupUsage)
		}
		destination := filepath.Join(*directory, backup.LogicalFilename(meta.CreatedAt, *sanitised, passphrase != ""))
		adoption, err := libraryadoption.Open(ctx, adoptionRoots, stateDir)
		if err != nil {
			return err
		}
		if err := adoption.CheckWrite(ctx, destination); err != nil {
			return err
		}
		var db *sql.DB
		engine := backup.DialectSQLite
		if database.IsPostgres() {
			engine = backup.DialectPostgres
			var closeDB func()
			db, closeDB, err = database.OpenPostgresDB(ctx)
			if err != nil {
				return err
			}
			defer closeDB()
		} else {
			if _, err := os.Stat(filepath.Join(stateDir, storage.DatabaseName)); err != nil {
				return fmt.Errorf("open catalog for export: %w", err)
			}
			state, err := storage.Open(ctx, stateDir)
			if err != nil {
				return err
			}
			defer state.Close()
			db = state.DB
		}
		meta.SchemaVersion, err = backup.CurrentSchemaVersion(ctx, db)
		if err != nil {
			return err
		}
		counts, err := backup.ExportLogical(ctx, db, destination, backup.LogicalOptions{Meta: meta, Dialect: engine, Sanitised: *sanitised})
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "Wrote logical archive", destination)
		return json.NewEncoder(out).Encode(counts)
	}
	archive := flags.String("archive", "", "logical archive to stage")
	confirm := flags.Bool("confirm-sanitised", false, "confirm that credentials will have to be re-entered")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *archive == "" || flags.NArg() != 0 {
		return errors.New(dbBackupUsage)
	}
	file, err := os.Open(*archive)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := os.MkdirAll(stateDir, 0750); err != nil {
		return err
	}
	lock, err := storage.LockStateDir(stateDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	manifest, counts, err := store.StageLogicalImport(ctx, stateDir, file, backup.LogicalOptions{Meta: meta, ConfirmSanitised: *confirm}, true, "")
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "Logical import staged. Start Bonnyread to apply it.")
	if manifest.Sanitised {
		fmt.Fprintln(out, "Set BOOTSTRAP_OWNER_USERNAME to an existing enabled Owner and BOOTSTRAP_OWNER_PASSWORD_FILE to the new password file before starting.")
	}
	return json.NewEncoder(out).Encode(counts)
}
