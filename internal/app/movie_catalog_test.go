package app

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/gpdl49/bonnyread/internal/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/store/model"
)

// Evaluation reads the profile binding and monitoring from the movie's
// TitleSlot and ItemSlot, and a slot profile change reaches the TitleSlot
// (DOM-043, PRF-084, RDM-005).
func TestMovieEvaluationReadsTheTitleSlot(t *testing.T) {
	h := openIdentityApp(t, nil)
	ctx := t.Context()
	owner := cookieCredential(h.login())
	c := h.core.store.Catalog
	m := c.Movie.Create().SetMetadataID("fixture:slot").SetTitle("Lantern Harbor").SetYear(2024).SetSlot(Slot).SaveX(ctx)
	var projection store.MovieProjection
	if err := h.core.store.Transact(ctx, func(tx *store.Tx) (err error) {
		projection, err = store.ProjectMovie(ctx, tx, m.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if projection.TitleSlotID == 0 {
		t.Fatalf("movie not projected onto a title slot: %+v", projection)
	}
	m = c.Movie.GetX(ctx, m.ID)
	items := []model.QualityProfileItem{{Name: "WEBDL-1080p", Qualities: []string{"WEBDL-1080p"}, Allowed: true}}
	other := c.QualityProfile.Create().SetName("Other 1080p").SetMediaKind(qualityprofile.MediaKindMovie).
		SetItems(items).SetCutoff("WEBDL-1080p").SaveX(ctx)

	h.expect(h.send("PUT", "/api/v1/slot-profiles/"+Slot, fmt.Sprintf(`{"profileId":%d}`, other.ID), owner), 200, "")
	if got := c.TitleSlot.GetX(ctx, projection.TitleSlotID).QualityProfileID; got != other.ID {
		t.Fatalf("title slot profile after the slot link changed = %d, want %d", got, other.ID)
	}
	eval, err := loadMovieEvaluation(ctx, c, viewOf(t, c, m), evaluate.Interactive)
	if err != nil {
		t.Fatal(err)
	}
	if eval.profile == nil || eval.profile.ID != other.ID || !eval.target.Monitored {
		t.Fatalf("evaluation profile = %+v, monitored %v", eval.profile, eval.target.Monitored)
	}

	// The TitleSlot and ItemSlot are what evaluation reads.
	third := c.QualityProfile.Create().SetName("Third 1080p").SetMediaKind(qualityprofile.MediaKindMovie).
		SetItems(items).SetCutoff("WEBDL-1080p").SaveX(ctx)
	c.TitleSlot.UpdateOneID(projection.TitleSlotID).SetQualityProfileID(third.ID).ExecX(ctx)
	c.ItemSlot.UpdateOneID(projection.ItemSlotID).SetMonitored(false).ExecX(ctx)
	if eval, err = loadMovieEvaluation(ctx, c, viewOf(t, c, m), evaluate.Interactive); err != nil {
		t.Fatal(err)
	}
	if eval.profile == nil || eval.profile.ID != third.ID || eval.target.Monitored {
		t.Fatalf("evaluation profile = %+v, monitored %v", eval.profile, eval.target.Monitored)
	}
}

// testMovieItem returns the movie item of a legacy movies row, projecting
// the movie first if needed.
func testMovieItem(t testing.TB, tx *store.Tx, movieID int) int64 {
	t.Helper()
	id, err := store.MovieItemID(t.Context(), tx, movieID)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// storeMovieItem is testMovieItem in its own transaction.
func storeMovieItem(t testing.TB, s *store.Store, movieID int) int64 {
	t.Helper()
	var id int64
	if err := s.Transact(t.Context(), func(tx *store.Tx) (err error) {
		id, err = store.MovieItemID(t.Context(), tx, movieID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

// addTestMovieFile records a file of a legacy movies row in the catalog as an import would.
func addTestMovieFile(t testing.TB, s *store.Store, anchorID int, rootID, path string, size int64, source catalogfile.Source) *ent.CatalogFile {
	t.Helper()
	ctx := t.Context()
	var file *ent.CatalogFile
	if err := s.Transact(ctx, func(tx *store.Tx) (err error) {
		movieID, err := store.MovieItemID(ctx, tx, anchorID)
		if err != nil {
			return err
		}
		if file, err = store.AddMovieFile(ctx, tx, movieID, store.MovieFileInput{RootID: rootID, Path: path, SizeBytes: size, Source: source}); err != nil {
			return err
		}
		_, err = store.MovieFilesChanged(ctx, tx, movieID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return file
}

// testMovieFiles lists the catalog files of a legacy movies row, or every
// movie file for 0.
func testMovieFiles(t testing.TB, s *store.Store, anchorID int) []store.MovieFile {
	t.Helper()
	var files []store.MovieFile
	var err error
	if anchorID == 0 {
		files, err = store.MovieFiles(t.Context(), s.Catalog)
	} else {
		files, err = store.MovieFilesOf(t.Context(), s.Catalog, storeMovieItem(t, s, anchorID))
	}
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// viewOf loads the catalog view of a legacy movie row.
func viewOf(t testing.TB, client *ent.Client, row *ent.Movie) *store.Movie {
	t.Helper()
	m, err := store.MovieByAnchorID(t.Context(), client, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// apiID is the client-visible id of a legacy movie row: its item id,
// projecting the movie first when a test created the row directly.
func apiID(t testing.TB, s *store.Store, row *ent.Movie) string {
	t.Helper()
	var id int64
	if err := s.Transact(t.Context(), func(tx *store.Tx) (err error) {
		id, err = store.MovieItemID(t.Context(), tx, row.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return strconv.FormatInt(id, 10)
}
