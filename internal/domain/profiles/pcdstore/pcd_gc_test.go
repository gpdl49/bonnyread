package pcdstore

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdblob"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdtreefile"
)

// PRF-018: housekeeping drops manifests nothing pins and blobs no manifest
// lists, and keeps everything a pin or a pinned schema tag uses.
func TestPcdCollectGarbage(t *testing.T) {
	eachEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		s := openTestStore(t, ctx, t.TempDir(), config)
		db, err := s.LinkPcdDatabase(ctx, PcdLinkSpec{Name: "Synthetic", ShortName: "syn", RepoURL: "https://example.test/db"})
		pcdCheck(t, err)
		applyPull(t, s, db, "c1", nil)
		applyPull(t, s, db, "c2", nil)
		pinned, ok, err := s.LoadPcdTree(ctx, db, "c2")
		if err != nil || !ok {
			t.Fatalf("pinned tree = %v, %v", ok, err)
		}

		// Strays: a manifest of a database that is gone (sharing a blob
		// with the pin), a dependency tag nothing pins, and a loose blob.
		shared := blobHash(pinned["pcd.json"])
		blob := func(content string) string {
			id := blobHash([]byte(content))
			s.Catalog.PcdBlob.Create().SetID(id).SetContent([]byte(content)).ExecX(ctx)
			return id
		}
		stray, loose := blob("stray"), blob("loose")
		s.Catalog.PcdTreeFile.Create().SetOwner(pcdtreefile.OwnerDatabase).SetOwnerKey("999").SetCommit("gone").SetPath("pcd.json").SetBlobID(shared).ExecX(ctx)
		s.Catalog.PcdTreeFile.Create().SetOwner(pcdtreefile.OwnerDatabase).SetOwnerKey("999").SetCommit("gone").SetPath("ops/1.sql").SetBlobID(stray).ExecX(ctx)
		s.Catalog.PcdTreeFile.Create().SetOwner(pcdtreefile.OwnerDependency).SetOwnerKey("https://github.com/dictionarry-hub/schema@0.9.0").
			SetCommit("old").SetPath("ops/0.schema.sql").SetBlobID(stray).ExecX(ctx)
		blobs := s.Catalog.PcdBlob.Query().CountX(ctx)

		got, err := s.CollectPcdGarbage(ctx)
		pcdCheck(t, err)
		if got.TreeFiles != 3 || got.Blobs < 2 {
			t.Fatalf("collected = %+v", got)
		}
		if s.Catalog.PcdBlob.Query().Where(pcdblob.IDIn(stray, loose)).ExistX(ctx) || !s.Catalog.PcdBlob.Query().Where(pcdblob.ID(shared)).ExistX(ctx) {
			t.Fatal("wrong blobs collected")
		}
		// c1's blob ("ops/1.sql" content c1) was orphaned by the pull to c2.
		if s.Catalog.PcdBlob.Query().Where(pcdblob.ID(blobHash([]byte("c1")))).ExistX(ctx) {
			t.Fatal("the previous pin's blob was kept")
		}
		if s.Catalog.PcdBlob.Query().CountX(ctx) != blobs-got.Blobs {
			t.Fatal("blob count does not match the result")
		}
		if tree, ok, err := s.LoadPcdTree(ctx, db, "c2"); err != nil || !ok || len(tree) != len(pinned) {
			t.Fatalf("pinned tree after collection = %v, %v", ok, err)
		}
		if _, _, ok, err := s.LoadPcdDependency(ctx, "https://github.com/dictionarry-hub/schema", "1.1.0"); err != nil || !ok {
			t.Fatalf("pinned dependency after collection = %v, %v", ok, err)
		}
		again, err := s.CollectPcdGarbage(ctx)
		pcdCheck(t, err)
		if again != (PcdGCResult{}) {
			t.Fatalf("second collection = %+v", again)
		}
	})
}

func blobHash(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}
