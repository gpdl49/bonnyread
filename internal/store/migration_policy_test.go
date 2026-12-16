package store

import (
	"testing"

	"ariga.io/atlas/sql/migrate"
)

func TestExpandOnlyMigration(t *testing.T) {
	cases := []struct {
		name string
		sql  string
		pass bool
	}{
		{"sqlite expand", "CREATE TABLE extra (id integer NOT NULL PRIMARY KEY); CREATE UNIQUE INDEX extra_id ON extra (id); ALTER TABLE [old] ADD COLUMN name text NOT NULL DEFAULT 'drop; rename';", true},
		{"postgres expand", `ALTER TABLE "public"."old" ADD COLUMN label varchar(12), ADD COLUMN enabled boolean DEFAULT false NOT NULL; CREATE INDEX "old_label" ON "public"."old" (label);`, true},
		{"safe comments", "ALTER TABLE old /* DROP TABLE old */ ADD COLUMN drop_note TEXT;", true},
		{"drop", "DROP TABLE old;", false},
		{"rebuild", "CREATE TABLE new_old(id int); INSERT INTO new_old SELECT * FROM old; DROP TABLE old;", false},
		{"rename", "ALTER TABLE old RENAME COLUMN foo TO bar;", false},
		{"narrow type", "ALTER TABLE old ALTER COLUMN label TYPE varchar(4);", false},
		{"new required column", "ALTER TABLE old ADD COLUMN size int NOT NULL;", false},
		{"null default", "ALTER TABLE old ADD COLUMN size int DEFAULT NULL NOT NULL;", false},
		{"sqlite parenthesised defaults", "ALTER TABLE `old` ADD COLUMN `quality` text NOT NULL DEFAULT (''); ALTER TABLE `old` ADD COLUMN `n` integer NOT NULL DEFAULT (3600);", true},
		{"parenthesised null default", "ALTER TABLE old ADD COLUMN size int NOT NULL DEFAULT (NULL);", false},
		{"parenthesised expression default", "ALTER TABLE old ADD COLUMN size int NOT NULL DEFAULT (1 + 2);", false},
		{"parenthesised function default", "ALTER TABLE old ADD COLUMN at text NOT NULL DEFAULT (CURRENT_TIMESTAMP);", false},
		{"fake default", `ALTER TABLE old ADD COLUMN "default" int NOT NULL;`, false},
		{"set not null", "ALTER TABLE old ALTER COLUMN size SET NOT NULL;", false},
		{"check", "ALTER TABLE old ADD COLUMN size int CHECK (size > 0);", false},
		{"unique", "CREATE UNIQUE INDEX old_key ON old (id);", false},
		{"conditional new table", "CREATE TABLE IF NOT EXISTS old (id int); CREATE UNIQUE INDEX old_key ON old (id);", false},
		{"opaque procedure", "DO $$ BEGIN EXECUTE 'DROP TABLE old'; END $$;", false},
		{"table inheritance", "CREATE TABLE child (id int) INHERITS (old);", false},
		{"mixed alter", "ALTER TABLE old ADD COLUMN x text, DROP COLUMN y;", false},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if err := LintCatalogMigration("test.sql", []byte(tt.sql), false); (err == nil) != tt.pass {
				t.Fatalf("allowed = %v, want %v (%v)", err == nil, tt.pass, err)
			}
		})
	}
	exception := []byte("-- bonnyread: D25 removed obsolete assignments\nDROP TABLE assignments;")
	if err := LintCatalogMigration("test.sql", exception, true); err != nil {
		t.Fatal(err)
	}
	if err := LintCatalogMigration("test.sql", exception, false); err == nil {
		t.Fatal("accepted D25 exception after the first release")
	}
}

func TestMigrationHistoryCompatibility(t *testing.T) {
	files := []migrate.File{migrate.NewLocalFile("02_first.sql", nil), migrate.NewLocalFile("04_second.sql", nil)}
	record := func(version string, compatible bool) recordedRevision {
		return recordedRevision{&migrate.Revision{Version: version, Applied: 1, Total: 1}, compatible}
	}
	base := []recordedRevision{record("02", false), record("04", true)}
	partial := record("05", true)
	partial.Applied = 0
	for _, tt := range []struct {
		name    string
		history []recordedRevision
		allow   bool
	}{
		{"marked newer suffix", append(base, record("05", true)), true},
		{"unmarked newer version", append(base, record("05", false)), false},
		{"unknown older version", append(base, record("01", true)), false},
		{"unknown version in the middle", append(base, record("03", true)), false},
		{"partial newer revision", append(base, partial), false},
		{"known revision missing", []recordedRevision{base[0], record("05", true)}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := checkRevisionHistory(files, tt.history); (err == nil) != tt.allow {
				t.Fatalf("allowed = %v, want %v (%v)", err == nil, tt.allow, err)
			}
		})
	}
}
