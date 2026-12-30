package store

import (
	"strings"
	"testing"

	"entgo.io/ent/dialect"
)

const movieCatalogMigration = "_movie_catalog_projection.sql"

// The projection columns must stay expand-only without a D25 exception, so
// N-1 nodes keep running beside the new schema (ARC-049, E1.5).
func TestMovieCatalogMigrationIsExpandOnly(t *testing.T) {
	for _, engine := range []string{dialect.SQLite, dialect.Postgres} {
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
			if strings.HasSuffix(file.Name(), movieCatalogMigration) {
				found = true
				if strings.Contains(string(file.Bytes()), prereleaseException) {
					t.Errorf("%s: %s uses a D25 exception", engine, file.Name())
				}
				if err := LintCatalogMigration(file.Name(), file.Bytes(), false); err != nil {
					t.Errorf("%s: %v", engine, err)
				}
			}
		}
		if !found {
			t.Errorf("%s: missing the movie catalog migration", engine)
		}
	}
}

const movieCatalogFilesMigration = "_movie_catalog_files.sql"

// The catalog_files columns and extras table are expand-only too.
func TestMovieCatalogFilesMigrationIsExpandOnly(t *testing.T) {
	for _, engine := range []string{dialect.SQLite, dialect.Postgres} {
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
			if strings.HasSuffix(file.Name(), movieCatalogFilesMigration) {
				found = true
				if strings.Contains(string(file.Bytes()), prereleaseException) {
					t.Errorf("%s: %s uses a D25 exception", engine, file.Name())
				}
				if err := LintCatalogMigration(file.Name(), file.Bytes(), false); err != nil {
					t.Errorf("%s: %v", engine, err)
				}
			}
		}
		if !found {
			t.Errorf("%s: missing the movie catalog files migration", engine)
		}
	}
}
