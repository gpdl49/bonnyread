package storetest

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

// SeedLegacyMovieRoot supplies the root and profile created by a startup
// before the legacy movie tables were removed.
func SeedLegacyMovieRoot(t *testing.T, db *sql.DB, postgres bool) {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC()
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO root_folders (id, path, media_kind, marker, default_import, created_at)
			SELECT 'library', '/library', 'movie', '00000000-0000-4000-8000-0000000000aa', ?, ?
			WHERE NOT EXISTS (SELECT 1 FROM root_folders WHERE media_kind = 'movie' AND default_import = ?)`, []any{true, now, true}},
		{`UPDATE media_files SET root_id = 'library' WHERE root_id = ''`, nil},
		{`INSERT INTO quality_profiles (name, media_kind, items, cutoff, created_at, updated_at)
			SELECT 'Legacy fixture', 'movie', '[]', 'WEBDL-1080p', ?, ?
			WHERE NOT EXISTS (SELECT 1 FROM quality_profiles WHERE media_kind = 'movie')`, []any{now, now}},
	} {
		if _, err := db.ExecContext(ctx, bindLegacySeed(postgres, statement.query), statement.args...); err != nil {
			t.Fatalf("%s: %v", statement.query, err)
		}
	}
}

func bindLegacySeed(postgres bool, query string) string {
	if !postgres {
		return query
	}
	parts := strings.Split(query, "?")
	var out strings.Builder
	out.WriteString(parts[0])
	for i, part := range parts[1:] {
		fmt.Fprintf(&out, "$%d", i+1)
		out.WriteString(part)
	}
	return out.String()
}
