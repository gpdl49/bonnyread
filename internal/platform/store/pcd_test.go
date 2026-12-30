package store

import (
	"slices"
	"strings"
	"testing"

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"
)

const pcdMigration = "_pcd_patches.sql"

func TestPcdMigrationIsAdditive(t *testing.T) {
	versions := map[string]string{}
	for _, engine := range []string{dialect.SQLite, dialect.Postgres} {
		dir, err := catalogMigrationDir(engine)
		if err != nil {
			t.Fatal(err)
		}
		files, err := dir.Files()
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(files, func(file migrate.File) bool {
			return strings.HasSuffix(file.Name(), pcdMigration)
		})
		if at < 0 {
			t.Fatalf("%s: missing %s", engine, pcdMigration)
		}
		pcd := files[at]
		versions[engine] = pcd.Version()
		if err := LintCatalogMigration(pcd.Name(), pcd.Bytes(), false); err != nil {
			t.Errorf("%s: %v", engine, err)
		}
		for _, statement := range strings.Split(string(pcd.Bytes()), "\n") {
			if s := strings.TrimSpace(statement); s != "" && !strings.HasPrefix(s, "--") &&
				!strings.HasPrefix(s, "CREATE TABLE") && !strings.HasPrefix(s, "CREATE INDEX") && !strings.HasPrefix(s, "CREATE UNIQUE INDEX") {
				t.Errorf("%s: non-additive statement %q", engine, s)
			}
		}
	}
	if versions[dialect.SQLite] != versions[dialect.Postgres] {
		t.Fatalf("dialect versions differ: %v", versions)
	}
}
