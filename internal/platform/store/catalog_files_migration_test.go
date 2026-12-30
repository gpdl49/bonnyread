package store

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"

	"github.com/google/uuid"
)

const catalogFilesMigration = "_catalog_files.sql"

// The migration must stay expand-only without a D25 exception, so that older
// PostgreSQL nodes keep running beside it.
func TestCatalogFilesMigrationIsExpandOnly(t *testing.T) {
	for _, engine := range []string{dialect.SQLite, dialect.Postgres} {
		if _, err := schemaVersions(engine); err != nil { // validates atlas.sum
			t.Fatalf("%s: %v", engine, err)
		}
		dir, err := catalogMigrationDir(engine)
		if err != nil {
			t.Fatal(err)
		}
		files, err := dir.Files()
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, file := range files {
			if strings.HasSuffix(file.Name(), catalogFilesMigration) {
				found = true
				if err := LintCatalogMigration(file.Name(), file.Bytes(), false); err != nil {
					t.Errorf("%s: %v", engine, err)
				}
			}
		}
		if !found {
			t.Errorf("%s: missing the catalog files migration", engine)
		}
	}
}

// insertLegacyTVActive writes a submitting tv_downloads row, from before TV
// downloads moved onto downloads, that holds its slot.
func insertLegacyTVActive(t *testing.T, db *sql.DB, postgres bool, itemSlotID int64, key string) {
	t.Helper()
	now := time.Now().UTC()
	_, err := db.ExecContext(t.Context(), Bind(postgres, `INSERT INTO tv_downloads (id, created_at, updated_at, item_slot_id, active_item_slot_id,
		release_id, indexer_id, release_title, nzb_url) VALUES (?, ?, ?, ?, ?, ?, ?, 'The.Paper.Lighthouse.S01E02.1080p.WEB-DL', ?)`),
		uuid.NewString(), now, now, itemSlotID, itemSlotID, "managed:"+tvAcquisitionIndexer+":"+key, tvAcquisitionIndexer, "http://127.0.0.1/api?t=get&id="+key)
	if err != nil {
		t.Fatal(err)
	}
}
