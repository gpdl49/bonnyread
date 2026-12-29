package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

var fixtureVersions = []string{"20261212161723", "20261212165440"}

type tarMember struct {
	name     string
	typeflag byte
	body     []byte
	linkname string
}

func fixtureManifest(mutate func(*Manifest)) Manifest {
	manifest := Meta{
		AppVersion:    "0.0.0-test",
		SchemaVersion: fixtureVersions[1],
		Node:          "test-node",
		Kind:          KindManual,
		CreatedAt:     time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC),
	}.manifest()
	if mutate != nil {
		mutate(&manifest)
	}
	return manifest
}

func manifestBytes(t *testing.T, manifest Manifest) []byte {
	t.Helper()
	raw, err := encodeManifest(manifest)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// fixtureDatabase returns a small SQLite file with an Atlas ledger at the
// given versions and a parent/child pair for foreign key checks.
func fixtureDatabase(t *testing.T, versions []string, setup ...string) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture.db")
	db, err := sql.Open("sqlite", urlPath{path: path}.sqliteURL())
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{
		"CREATE TABLE bonnyread_atlas_revisions (version TEXT PRIMARY KEY NOT NULL, revision BLOB NOT NULL)",
		"CREATE TABLE parent (id INTEGER PRIMARY KEY)",
		"CREATE TABLE child (id INTEGER PRIMARY KEY, parent_id INTEGER REFERENCES parent(id))",
		"INSERT INTO parent (id) VALUES (1)",
		"INSERT INTO child (id, parent_id) VALUES (1, 1)",
	}
	for _, version := range versions {
		statements = append(statements, "INSERT INTO bonnyread_atlas_revisions VALUES ('"+version+"', x'00')")
	}
	for _, statement := range append(statements, setup...) {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func writeArchive(t *testing.T, members []tarMember, trailing []byte) string {
	t.Helper()
	var plain bytes.Buffer
	writer := tar.NewWriter(&plain)
	for _, member := range members {
		typeflag := member.typeflag
		if typeflag == 0 {
			typeflag = tar.TypeReg
		}
		header := &tar.Header{Name: member.name, Typeflag: typeflag, Mode: 0600, Linkname: member.linkname, Format: tar.FormatPAX}
		if typeflag == tar.TypeReg {
			header.Size = int64(len(member.body))
		}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if typeflag == tar.TypeReg {
			if _, err := writer.Write(member.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	plain.Write(trailing)
	path := filepath.Join(t.TempDir(), "archive.tar.zst")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	encoder, err := zstd.NewWriter(out)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := encoder.Write(plain.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := encoder.Close(); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func goodMembers(t *testing.T) []tarMember {
	return []tarMember{
		{name: ManifestName, body: manifestBytes(t, fixtureManifest(nil))},
		{name: ArchiveDatabaseName, body: fixtureDatabase(t, fixtureVersions)},
	}
}

// liveState creates a state directory with a live database and returns its digest.
func liveState(t *testing.T) (string, [32]byte) {
	t.Helper()
	dir := t.TempDir()
	state, err := storage.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.DB.Exec("CREATE TABLE live_probe (v TEXT); INSERT INTO live_probe VALUES ('live')"); err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	return dir, liveDigest(t, dir)
}

func liveDigest(t *testing.T, dir string) [32]byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, storage.DatabaseName))
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(raw)
}

func assertNothingStaged(t *testing.T, dir string, digest [32]byte) {
	t.Helper()
	if RestorePending(dir) {
		t.Fatal("restore-pending exists after a failed stage")
	}
	if leftovers, _ := restoreLeftovers(dir); len(leftovers) != 0 {
		t.Fatalf("leftover staging files %v", leftovers)
	}
	if liveDigest(t, dir) != digest {
		t.Fatal("live database changed")
	}
}

func stage(dir, archive string) (Staged, error) {
	return StageRestore(context.Background(), StageOptions{StateDir: dir, Archive: archive, SchemaVersions: fixtureVersions})
}

func TestStageRestoreAcceptsValidArchive(t *testing.T) {
	dir, digest := liveState(t)
	staged, err := stage(dir, writeArchive(t, goodMembers(t), nil))
	if err != nil {
		t.Fatal(err)
	}
	if staged.Dir != filepath.Join(dir, RestorePendingDir) || staged.Manifest.SchemaVersion != fixtureVersions[1] {
		t.Fatalf("staged %+v", staged)
	}
	for _, name := range []string{ArchiveDatabaseName, ManifestName, restoreReadyName} {
		if _, err := os.Stat(filepath.Join(staged.Dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if liveDigest(t, dir) != digest {
		t.Fatal("staging changed the live database")
	}
	if _, err := stage(dir, writeArchive(t, goodMembers(t), nil)); !errors.Is(err, ErrRestorePending) {
		t.Fatalf("second stage returned %v", err)
	}
}

func TestStageRestoreRejectsBadArchives(t *testing.T) {
	db := fixtureDatabase(t, fixtureVersions)
	manifest := func(mutate func(*Manifest)) tarMember {
		return tarMember{name: ManifestName, body: manifestBytes(t, fixtureManifest(mutate))}
	}
	dbMember := tarMember{name: ArchiveDatabaseName, body: db}
	cases := []struct {
		name     string
		members  []tarMember
		trailing []byte
		want     error
	}{
		{"schema newer", []tarMember{manifest(func(m *Manifest) { m.SchemaVersion = "20991231235959" }), dbMember}, nil, ErrSchemaTooNew},
		{"schema unknown", []tarMember{manifest(func(m *Manifest) { m.SchemaVersion = "20200101000000" }), dbMember}, nil, ErrSchemaUnknown},
		{"dialect mismatch", []tarMember{manifest(func(m *Manifest) { m.Dialect = "postgres" }), dbMember}, nil, ErrDialectMismatch},
		{"encrypted flag", []tarMember{manifest(func(m *Manifest) { m.Encrypted = true }), dbMember}, nil, ErrEncryptedArchive},
		{"unknown format", []tarMember{manifest(func(m *Manifest) { m.FormatVersion = 2 }), dbMember}, nil, ErrUnsupportedManifest},
		{"manifest schema differs from database", []tarMember{manifest(func(m *Manifest) { m.SchemaVersion = fixtureVersions[0] }), dbMember}, nil, ErrUnsupportedManifest},
		{"unknown manifest field", []tarMember{{name: ManifestName, body: []byte(`{"format_version":1,"surprise":true}`)}, dbMember}, nil, ErrCorruptArchive},
		{"oversized manifest", []tarMember{{name: ManifestName, body: bytes.Repeat([]byte(" "), MaxManifestBytes+1)}, dbMember}, nil, ErrArchiveLimit},
		{"path traversal", []tarMember{manifest(nil), {name: "../" + ArchiveDatabaseName, body: db}}, nil, ErrUnsafeMember},
		{"absolute path", []tarMember{manifest(nil), {name: "/" + ArchiveDatabaseName, body: db}}, nil, ErrUnsafeMember},
		{"nested path", []tarMember{manifest(nil), {name: "x/" + ArchiveDatabaseName, body: db}}, nil, ErrUnsafeMember},
		{"symlink", []tarMember{manifest(nil), {name: ArchiveDatabaseName, typeflag: tar.TypeSymlink, linkname: "/etc/passwd"}}, nil, ErrUnsafeMember},
		{"hardlink", []tarMember{manifest(nil), {name: ArchiveDatabaseName, typeflag: tar.TypeLink, linkname: ManifestName}}, nil, ErrUnsafeMember},
		{"device", []tarMember{manifest(nil), {name: ArchiveDatabaseName, typeflag: tar.TypeChar}}, nil, ErrUnsafeMember},
		{"directory", []tarMember{manifest(nil), {name: ArchiveDatabaseName, typeflag: tar.TypeDir}}, nil, ErrUnsafeMember},
		{"extra member", []tarMember{manifest(nil), {name: "extra.txt", body: []byte("x")}}, nil, ErrUnsafeMember},
		{"too many entries", []tarMember{manifest(nil), dbMember, {name: "extra.txt", body: []byte("x")}}, nil, ErrArchiveLimit},
		{"database before manifest", []tarMember{dbMember, manifest(nil)}, nil, ErrUnsafeMember},
		{"duplicate manifest", []tarMember{manifest(nil), manifest(nil)}, nil, ErrUnsafeMember},
		{"missing database", []tarMember{manifest(nil)}, nil, ErrCorruptArchive},
		{"data after tar trailer", []tarMember{manifest(nil), dbMember}, []byte("hidden"), ErrUnsafeMember},
		{"not sqlite", []tarMember{manifest(nil), {name: ArchiveDatabaseName, body: bytes.Repeat([]byte("x"), 8192)}}, nil, ErrIntegrity},
		{"no migration ledger", []tarMember{manifest(nil), {name: ArchiveDatabaseName, body: fixtureDatabase(t, nil, "DROP TABLE bonnyread_atlas_revisions")}}, nil, ErrUnsupportedManifest},
		{"unknown database migration", []tarMember{manifest(nil), {name: ArchiveDatabaseName, body: fixtureDatabase(t, []string{"20261212161723", "20261212165440", "20201010101010"})}}, nil, ErrSchemaUnknown},
		{"foreign key violation", []tarMember{manifest(nil), {name: ArchiveDatabaseName, body: fixtureDatabase(t, fixtureVersions, "PRAGMA foreign_keys=OFF", "INSERT INTO child (id, parent_id) VALUES (2, 99)")}}, nil, ErrIntegrity},
		{"newer River migration", []tarMember{manifest(nil), {name: ArchiveDatabaseName, body: fixtureDatabase(t, fixtureVersions,
			"CREATE TABLE river_migration (line TEXT NOT NULL, version INTEGER NOT NULL, created_at timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP, PRIMARY KEY (line, version))",
			"INSERT INTO river_migration (line, version) VALUES ('main', 9999)")}}, nil, ErrSchemaTooNew},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, digest := liveState(t)
			_, err := stage(dir, writeArchive(t, tc.members, tc.trailing))
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			assertNothingStaged(t, dir, digest)
		})
	}
}

func TestStageRestoreRejectsOversizedDatabase(t *testing.T) {
	dir, digest := liveState(t)
	_, err := StageRestore(context.Background(), StageOptions{
		StateDir: dir, Archive: writeArchive(t, goodMembers(t), nil),
		SchemaVersions: fixtureVersions, MaxDatabaseBytes: 1024,
	})
	if !errors.Is(err, ErrArchiveLimit) {
		t.Fatalf("got %v", err)
	}
	assertNothingStaged(t, dir, digest)
}

func TestStageRestoreRejectsTruncatedAndEncrypted(t *testing.T) {
	raw, err := os.ReadFile(writeArchive(t, goodMembers(t), nil))
	if err != nil {
		t.Fatal(err)
	}
	cuts := map[string]int{"half": len(raw) / 2, "missing checksum": len(raw) - 4, "last byte": len(raw) - 1, "header only": 8}
	for name, cut := range cuts {
		t.Run(name, func(t *testing.T) {
			dir, digest := liveState(t)
			path := filepath.Join(t.TempDir(), "truncated.tar.zst")
			if err := os.WriteFile(path, raw[:cut], 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := stage(dir, path); !errors.Is(err, ErrCorruptArchive) {
				t.Fatalf("got %v", err)
			}
			assertNothingStaged(t, dir, digest)
		})
	}
	t.Run("age ciphertext", func(t *testing.T) {
		dir, digest := liveState(t)
		path := filepath.Join(t.TempDir(), "encrypted.tar.zst.age")
		if err := os.WriteFile(path, []byte("age-encryption.org/v1\n-> scrypt abc 18\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := stage(dir, path); !errors.Is(err, ErrEncryptedArchive) {
			t.Fatalf("got %v", err)
		}
		assertNothingStaged(t, dir, digest)
	})
}

func TestStageRestoreRejectsCorruptDatabase(t *testing.T) {
	db := fixtureDatabase(t, fixtureVersions,
		"CREATE TABLE bulk (id INTEGER PRIMARY KEY, v TEXT)",
		"CREATE INDEX bulk_v ON bulk (v)",
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 2000) INSERT INTO bulk (v) SELECT printf('value-%05d', i) FROM n",
	)
	path := filepath.Join(t.TempDir(), "probe.db")
	if err := os.WriteFile(path, db, 0600); err != nil {
		t.Fatal(err)
	}
	probe, err := sql.Open("sqlite", urlPath{path: path}.sqliteURL())
	if err != nil {
		t.Fatal(err)
	}
	var root, pageSize int
	if err := probe.QueryRow("SELECT rootpage FROM sqlite_master WHERE name = 'bulk_v'").Scan(&root); err != nil {
		t.Fatal(err)
	}
	if err := probe.QueryRow("PRAGMA page_size").Scan(&pageSize); err != nil {
		t.Fatal(err)
	}
	probe.Close()
	offset := (root - 1) * pageSize
	copy(db[offset+8:offset+pageSize], bytes.Repeat([]byte{0xA5}, pageSize-8))

	dir, digest := liveState(t)
	members := []tarMember{{name: ManifestName, body: manifestBytes(t, fixtureManifest(nil))}, {name: ArchiveDatabaseName, body: db}}
	if _, err := stage(dir, writeArchive(t, members, nil)); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("got %v", err)
	}
	assertNothingStaged(t, dir, digest)
}

func TestStageRestoreLockContention(t *testing.T) {
	dir, _ := liveState(t)
	running, err := storage.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stage(dir, writeArchive(t, goodMembers(t), nil)); !errors.Is(err, storage.ErrWriterActive) {
		t.Fatalf("stage beside running service returned %v", err)
	}
	if RestorePending(dir) {
		t.Fatal("staged while the service held the lock")
	}
	if err := running.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := stage(dir, writeArchive(t, goodMembers(t), nil)); err != nil {
		t.Fatal(err)
	}
	running, err = storage.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer running.Close()
	if _, err := ApplyPendingRestore(context.Background(), dir, time.Now()); !errors.Is(err, storage.ErrWriterActive) {
		t.Fatalf("swap beside running service returned %v", err)
	}
}

func TestStageRestoreInterruptedBeforePublish(t *testing.T) {
	dir, digest := liveState(t)
	reset := SetRestoreStepHook(func(step string) error {
		if step == "stage-publish" {
			return errors.New("simulated crash")
		}
		return nil
	})
	defer reset()
	if _, err := stage(dir, writeArchive(t, goodMembers(t), nil)); err == nil {
		t.Fatal("interrupted stage succeeded")
	}
	assertNothingStaged(t, dir, digest)
}

func TestApplyPendingRestoreRefusesInvalidPending(t *testing.T) {
	ctx := context.Background()
	t.Run("missing marker", func(t *testing.T) {
		dir, digest := liveState(t)
		if err := os.MkdirAll(filepath.Join(dir, RestorePendingDir), 0750); err != nil {
			t.Fatal(err)
		}
		if _, err := ApplyPendingRestore(ctx, dir, time.Now()); !errors.Is(err, ErrRestoreInvalid) {
			t.Fatalf("got %v", err)
		}
		if liveDigest(t, dir) != digest {
			t.Fatal("live database changed")
		}
	})
	t.Run("tampered database", func(t *testing.T) {
		dir, digest := liveState(t)
		staged, err := stage(dir, writeArchive(t, goodMembers(t), nil))
		if err != nil {
			t.Fatal(err)
		}
		file, err := os.OpenFile(filepath.Join(staged.Dir, ArchiveDatabaseName), os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		file.Write([]byte("tamper"))
		file.Close()
		if _, err := ApplyPendingRestore(ctx, dir, time.Now()); !errors.Is(err, ErrRestoreInvalid) {
			t.Fatalf("got %v", err)
		}
		if liveDigest(t, dir) != digest || !RestorePending(dir) {
			t.Fatal("failed swap changed state")
		}
	})
	t.Run("abandoned staging only", func(t *testing.T) {
		dir, digest := liveState(t)
		leftover := filepath.Join(dir, ".restore-staging-123")
		if err := os.MkdirAll(leftover, 0750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(leftover, ArchiveDatabaseName), []byte("partial"), 0600); err != nil {
			t.Fatal(err)
		}
		applied, err := ApplyPendingRestore(ctx, dir, time.Now())
		if err != nil || applied != nil {
			t.Fatalf("applied %+v, err %v", applied, err)
		}
		assertNothingStaged(t, dir, digest)
	})
}

func TestRestoreMarkerRoundTrip(t *testing.T) {
	dir, _ := liveState(t)
	staged, err := stage(dir, writeArchive(t, goodMembers(t), nil))
	if err != nil {
		t.Fatal(err)
	}
	marker, err := readMarker(staged.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if marker.SHA256 != staged.SHA256 || marker.Size != staged.Size || marker.Manifest != staged.Manifest {
		raw, _ := json.Marshal(marker)
		t.Fatalf("marker %s", raw)
	}
}
