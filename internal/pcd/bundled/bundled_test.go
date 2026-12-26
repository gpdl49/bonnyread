package bundled

import (
	"testing"
	"testing/fstest"
)

func TestReleaseTreeCarriesNoSnapshot(t *testing.T) {
	// The repository commits no snapshot (snapshot/README.md).
	if _, ok, err := Load(); ok || err != nil {
		t.Fatalf("Load = %v, %v", ok, err)
	}
}

func TestRead(t *testing.T) {
	fsys := fstest.MapFS{
		"s/snapshot.json":         {Data: []byte(`{"repository":"https://example.test/db","branch":"v2","commit":"c1","schemaUrl":"https://example.test/schema","schemaTag":"1.1.0","schemaCommit":"s1"}`)},
		"s/database/pcd.json":     {Data: []byte(`{}`)},
		"s/database/ops/1.a.sql":  {Data: []byte(`SELECT 1;`)},
		"s/database/.github/x":    {Data: []byte(`ignored`)},
		"s/schema/pcd.json":       {Data: []byte(`{}`)},
		"s/schema/ops/0.base.sql": {Data: []byte(`SELECT 1;`)},
	}
	s, ok, err := Read(fsys, "s")
	if err != nil || !ok {
		t.Fatalf("Read = %v, %v", ok, err)
	}
	if s.Commit != "c1" || len(s.Database) != 2 || string(s.Database["ops/1.a.sql"]) != "SELECT 1;" || len(s.Schema) != 2 {
		t.Fatalf("snapshot = %+v", s)
	}
	delete(fsys, "s/schema/pcd.json")
	if _, _, err := Read(fsys, "s"); err == nil {
		t.Fatal("a schema without pcd.json was accepted")
	}
}
