package store

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/metadatarefresh"
)

const metadataDocsMigration = "_metadata_docs.sql"

func TestMetadataDocsMigrationIsExpandOnly(t *testing.T) {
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
			if strings.HasSuffix(file.Name(), metadataDocsMigration) {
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
			t.Errorf("%s: missing the metadata docs migration", engine)
		}
	}
}

// Invented documents only; TMDb data must not be committed (MET-065 tests).
func TestTMDbTermsDeadlineAndPurge(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx := t.Context()
		s, err := OpenConfigured(ctx, t.TempDir(), config, BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		c := s.Catalog
		const tmdbAge = 180 * 24 * time.Hour
		t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

		series := c.Entity.Create().SetKind(entity.KindSeries).SetTitle("Invented Show").SetSortTitle("invented show").
			SetCleanTitle("invented show").SaveX(ctx)
		c.ExternalID.Create().SetEntityID(series.ID).SetProvider("tvdb").SetNamespace("series").SetValue("100").ExecX(ctx)
		c.ExternalID.Create().SetEntityID(series.ID).SetProvider("tmdb").SetNamespace("tv").SetValue("200").ExecX(ctx)

		put := func(source, kind, id string, at time.Time, age time.Duration, etag string) {
			t.Helper()
			if err := s.PutMetadataDoc(ctx, MetadataDocInput{Source: source, Kind: kind, SourceID: id,
				Doc:  json.RawMessage(`{"id":1,"name":"Invented","overview":"Invented text","poster_path":"/p.jpg"}`),
				Hash: []byte{1}, FetchedAt: at, HardMaxAge: age, ETag: etag}); err != nil {
				t.Fatal(err)
			}
		}
		put("tvdb", "series", "100", t0, 0, "")
		put("tmdb", "series", "200", t0, tmdbAge, `"v1"`)
		// Unrelated document with an earlier expiry.
		put("tmdb", "movie", "200", t0.Add(-24*time.Hour), tmdbAge, "")

		doc, err := s.MetadataDoc(ctx, "tvdb", "series", "100")
		if err != nil || doc.HardExpiresAt != nil {
			t.Fatalf("TVDB doc = %+v, %v; want no hard expiry", doc, err)
		}
		late := t0.Add(400 * 24 * time.Hour)
		root := c.MetadataRefresh.Create().SetRootSource("tvdb").SetRootKind("series").SetRootID("100").
			SetEntityID(series.ID).SetPolicy(metadatarefresh.PolicyTvContinuing).SetNextDueAt(late).SaveX(ctx)
		root, err = s.RefreshTermsDeadline(ctx, root.ID)
		if err != nil {
			t.Fatal(err)
		}
		deadline := t0.Add(tmdbAge)
		if root.TermsDeadline == nil || !root.TermsDeadline.Equal(deadline) {
			t.Fatalf("terms_deadline = %v, want %v", root.TermsDeadline, deadline)
		}
		if !root.NextDueAt.Equal(deadline.Add(-TermsRefreshMargin)) {
			t.Errorf("next_due_at = %v, want deadline - 7d", root.NextDueAt)
		}

		// A 304 relayed by a cache moves fetched_at only; one from TMDb resets the clock.
		t1 := t0.Add(10 * 24 * time.Hour)
		if err := s.TouchMetadataDoc(ctx, "tmdb", "series", "200", t1, tmdbAge, false); err != nil {
			t.Fatal(err)
		}
		doc, _ = s.MetadataDoc(ctx, "tmdb", "series", "200")
		if !doc.FetchedAt.Equal(t1) || !doc.HardExpiresAt.Equal(deadline) {
			t.Errorf("cached 304: fetched_at %v, hard_expires_at %v", doc.FetchedAt, doc.HardExpiresAt)
		}
		if err := s.TouchMetadataDoc(ctx, "tmdb", "series", "200", t1, tmdbAge, true); err != nil {
			t.Fatal(err)
		}
		doc, _ = s.MetadataDoc(ctx, "tmdb", "series", "200")
		if !doc.HardExpiresAt.Equal(t1.Add(tmdbAge)) {
			t.Errorf("TMDb 304: hard_expires_at %v", doc.HardExpiresAt)
		}
		if err := s.TouchMetadataDoc(ctx, "tmdb", "series", "999", t1, tmdbAge, true); !ent.IsNotFound(err) {
			t.Errorf("touching a missing doc: %v", err)
		}

		// The sweep purges expired TMDb documents only. Push the root's due
		// time out, as a planner that missed the deadline would leave it.
		c.MetadataRefresh.UpdateOneID(root.ID).SetNextDueAt(late.Add(time.Hour)).ExecX(ctx)
		sweep := t1.Add(tmdbAge).Add(time.Hour)
		purge := func(doc json.RawMessage) (json.RawMessage, []string, error) {
			return json.RawMessage(`{"id":1,"name":"Invented"}`), []string{"/p.jpg"}, nil
		}
		purged, err := s.PurgeExpiredMetadataDocs(ctx, "tmdb", sweep, purge)
		if err != nil {
			t.Fatal(err)
		}
		if len(purged) != 2 || purged[0].Kind != "movie" || purged[1].Kind != "series" || purged[1].Images[0] != "/p.jpg" {
			t.Fatalf("purged = %+v", purged)
		}
		doc, _ = s.MetadataDoc(ctx, "tmdb", "series", "200")
		if doc.PurgedAt == nil || doc.Etag != nil || len(doc.DocHash) != 0 || string(doc.Doc) == "" ||
			strings.Contains(string(doc.Doc), "overview") {
			t.Errorf("purged doc = %+v (%s)", doc, doc.Doc)
		}
		if doc, _ := s.MetadataDoc(ctx, "tvdb", "series", "100"); doc.PurgedAt != nil {
			t.Error("the TVDB document was purged")
		}
		if n, err := s.CountPurgedMetadataDocs(ctx, "tmdb"); err != nil || n != 2 {
			t.Errorf("purged count = %d, %v", n, err)
		}
		if again, err := s.PurgeExpiredMetadataDocs(ctx, "tmdb", sweep, purge); err != nil || len(again) != 0 {
			t.Errorf("second sweep = %+v, %v", again, err)
		}
		// A purged document cannot be revalidated by a 304.
		if err := s.TouchMetadataDoc(ctx, "tmdb", "series", "200", sweep, tmdbAge, true); !ent.IsNotFound(err) {
			t.Errorf("touching a purged doc: %v", err)
		}
		// The root depended on purged data and is due now.
		root = c.MetadataRefresh.GetX(ctx, root.ID)
		if !root.NextDueAt.Equal(sweep) {
			t.Errorf("next_due_at after purge = %v, want %v", root.NextDueAt, sweep)
		}

		// A full refresh restores the document.
		put("tmdb", "series", "200", sweep, tmdbAge, "")
		doc, _ = s.MetadataDoc(ctx, "tmdb", "series", "200")
		if doc.PurgedAt != nil || !doc.HardExpiresAt.Equal(sweep.Add(tmdbAge)) {
			t.Errorf("restored doc = %+v", doc)
		}
		if n, _ := s.CountPurgedMetadataDocs(ctx, "tmdb"); n != 1 {
			t.Errorf("purged count after refresh = %d", n)
		}
		if err := s.PutMetadataDoc(ctx, MetadataDocInput{Source: "tmdb", Kind: "movie", SourceID: "1",
			Doc: json.RawMessage(`{`), FetchedAt: sweep}); err == nil {
			t.Error("invalid JSON was stored")
		}
	})
}
