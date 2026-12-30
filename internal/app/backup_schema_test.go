package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/backup"
)

// A logical export recorded at a newer or unrecognised catalog schema fails
// its import job with a stable problem code and stages nothing.
func TestBackupImportRefusesNewerAndUnknownSchemas(t *testing.T) {
	// Start, export and import run under -race beside other batches in CI; 30 s was too tight.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	core, config := backupApp(t)
	if err := core.Start(ctx); err != nil {
		core.Close()
		t.Fatal(err)
	}
	defer func() {
		_ = core.Stop(context.Background())
		_ = core.Close()
	}()
	principal := httpapi.WithPrincipal(ctx, access.Principal{UserID: "owner", Grants: []string{"*"}})
	for version, code := range map[string]string{"29991231000000": "schema_too_new", "20000101000000": "schema_unknown"} {
		path := filepath.Join(t.TempDir(), "export.tar.zst")
		meta := backup.Meta{SchemaVersion: version, AppVersion: "test", Node: "test", CreatedAt: time.Now().UTC()}
		if _, err := backup.ExportLogical(ctx, core.store.State.DB, path, backup.LogicalOptions{Meta: meta, Dialect: backup.DialectSQLite}); err != nil {
			t.Fatal(err)
		}
		payload, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		core.backups.SetUploadLimit(int64(len(payload)))
		id, err := core.QueueBackupImport(principal, bytes.NewReader(payload), int64(len(payload)), false)
		if err != nil {
			t.Fatal(err)
		}
		assertBackupJob(t, principal, core, id, "cancelled")
		job, err := core.BackupJob(principal, id)
		if err != nil || job.Code != code || job.Detail == "" {
			t.Fatalf("%s: job = %+v (%v), want code %s", version, job, err, code)
		}
		if backup.RestorePending(config.StateDir) {
			t.Fatalf("%s: a refused import staged a restore", version)
		}
	}
}
