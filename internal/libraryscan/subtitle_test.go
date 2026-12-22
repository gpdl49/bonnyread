package libraryscan

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/subtitle"
	"github.com/gpdl49/bonnyread/internal/store/storetest"
)

func TestReconcileEmbeddedSubtitles(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testReconcileEmbedded(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { testReconcileEmbedded(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}

func testReconcileEmbedded(t *testing.T, config store.DatabaseConfig) {
	ctx := t.Context()
	db, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := db.Catalog.RootFolder.Create().SetID("tv").SetPath("/tv").SetMediaKind("tv").SetMarker(uuid.New()).SaveX(ctx)
	newFile := func(path string) *ent.CatalogFile {
		return db.Catalog.CatalogFile.Create().SetRootFolderID(root.ID).SetPath(path).SetSizeBytes(1).SaveX(ctx)
	}
	file, other := newFile("episode.mkv"), newFile("other.mkv")
	client := db.Catalog.Subtitle
	create := func(owner int64, origin subtitle.Origin) *ent.SubtitleCreate {
		return client.Create().SetMediaFileID(owner).SetOrigin(origin).SetLanguage("eng").SetFormat("srt")
	}
	manual := create(file.ID, subtitle.OriginManual).SetMods([]string{"original"}).SaveX(ctx)
	neighbor := create(other.ID, subtitle.OriginEmbedded).SetStreamIndex(0).SaveX(ctx)

	apply := func(info *MediaInfo, probeErr error) error {
		return db.Transact(ctx, func(tx *store.Tx) error {
			return ReconcileEmbeddedSubtitles(ctx, tx, file, info, probeErr)
		})
	}
	probe := &MediaInfo{SubtitleStreams: []SubtitleStream{
		{Index: 0, Codec: "subrip", Language: "pt-BR", Forced: true, HearingImpaired: true, Default: true},
		{Index: 7, Codec: "ass"},
	}}
	if err := apply(probe, nil); err != nil {
		t.Fatal(err)
	}
	embedded := func() *ent.SubtitleQuery {
		return client.Query().Where(subtitle.MediaFileIDEQ(file.ID), subtitle.OriginEQ(subtitle.OriginEmbedded))
	}
	first := embedded().Where(subtitle.StreamIndexEQ(0)).OnlyX(ctx)
	second := embedded().Where(subtitle.StreamIndexEQ(7)).OnlyX(ctx)
	if first.Format != "srt" || first.Language != "pt-BR" || !first.Hi || !first.Forced || !first.IsDefault || second.Language != "und" {
		t.Fatalf("wrong probe metadata: %v, %v", first, second)
	}
	assertOriginal := func() {
		t.Helper()
		if embedded().CountX(ctx) != 2 || client.GetX(ctx, first.ID).String() != first.String() || client.GetX(ctx, second.ID).String() != second.String() {
			t.Fatal("embedded rows changed")
		}
	}
	for _, step := range []struct {
		info *MediaInfo
		err  error
	}{{probe, nil}, {nil, nil}, {&MediaInfo{}, errors.New("probe failed")}} {
		if err := apply(step.info, step.err); err != nil {
			t.Fatal(err)
		}
		assertOriginal()
	}
	for _, tracks := range [][]SubtitleStream{{{Index: -1}}, {{Index: 2}, {Index: 2}}} {
		if err := apply(&MediaInfo{SubtitleStreams: tracks}, nil); err == nil {
			t.Fatal("accepted invalid stream indices")
		}
		assertOriginal()
	}
	for _, invalid := range []*ent.SubtitleCreate{
		create(file.ID, subtitle.OriginEmbedded).SetStreamIndex(0),
		create(file.ID, subtitle.OriginEmbedded).SetStreamIndex(-1),
		create(file.ID, subtitle.OriginEmbedded),
		create(file.ID, subtitle.OriginManual).SetStreamIndex(9),
		create(other.ID+1000, subtitle.OriginEmbedded).SetStreamIndex(0),
	} {
		if err := invalid.Exec(ctx); !ent.IsConstraintError(err) {
			t.Fatalf("expected a database constraint error, got %v", err)
		}
	}

	replacement := &MediaInfo{SubtitleStreams: []SubtitleStream{{Index: 0, Codec: "webvtt"}, {Index: 3, Codec: "hdmv_pgs_subtitle"}}}
	rollback := errors.New("abort surrounding scan")
	err = db.Transact(ctx, func(tx *store.Tx) error {
		if err := ReconcileEmbeddedSubtitles(ctx, tx, file, replacement, nil); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	assertOriginal()
	if err := apply(replacement, nil); err != nil {
		t.Fatal(err)
	}
	updated := client.GetX(ctx, first.ID)
	if embedded().CountX(ctx) != 2 || updated.Format != "vtt" || updated.Hi || updated.Forced || updated.IsDefault ||
		updated.Language != "und" || embedded().Where(subtitle.StreamIndexEQ(3)).OnlyX(ctx).Format != "pgs" {
		t.Fatalf("wrong replacement: %v", embedded().AllX(ctx))
	}
	if err := apply(&MediaInfo{}, nil); err != nil {
		t.Fatal(err)
	}
	if embedded().CountX(ctx) != 0 || client.GetX(ctx, neighbor.ID).String() != neighbor.String() || client.GetX(ctx, manual.ID).String() != manual.String() {
		t.Fatal("empty snapshot did not clear exactly this file's embedded rows")
	}
	// A legacy movie row can have exactly the same primary key. Its
	// lifetime is independent of the subtitle's canonical owner.
	movie := db.Catalog.Movie.Create().SetMetadataID("tmdb:1").SetTitle("Legacy").SetYear(2001).SetSlot("hd").SaveX(ctx)
	_, err = db.State.DB.ExecContext(ctx, "INSERT INTO media_files (id, movie_id, path, size_bytes, source) VALUES ($1, $2, 'legacy.mkv', 1, 'rescan')", file.ID, movie.ID)
	if err != nil {
		t.Fatal(err)
	}
	db.Catalog.MediaFile.DeleteOneID(int(file.ID)).ExecX(ctx)
	if !client.Query().Where(subtitle.ID(manual.ID)).ExistX(ctx) {
		t.Fatal("deleting a legacy file affected its numeric namesake")
	}
	db.Catalog.CatalogFile.DeleteOne(file).ExecX(ctx)
	if client.Query().OnlyIDX(ctx) != neighbor.ID {
		t.Fatal("wrong rows after file deletion")
	}
	if err := apply(&MediaInfo{}, nil); !ent.IsNotFound(err) {
		t.Fatalf("expected missing owner, got %v", err)
	}
}
