package app

import (
	"fmt"
	"testing"

	moviework "github.com/gpdl49/bonnyread/internal/kinds/movie"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Evaluation reads the profile binding and monitoring from the movie's
// TitleSlot and ItemSlot, and a slot profile change reaches the TitleSlot
// (DOM-043, PRF-084, RDM-005).
func TestMovieEvaluationReadsTheTitleSlot(t *testing.T) {
	h := openIdentityApp(t, nil)
	ctx := t.Context()
	owner := cookieCredential(h.login())
	c := h.core.store.Catalog
	m := newTestMovie(t, h.core.store, moviecatalog.MovieInput{Title: "Lantern Harbor", Year: 2024})
	if m.TitleSlotID == 0 || m.ItemSlotID == 0 {
		t.Fatalf("movie has no title slot: %+v", m)
	}
	items := []model.QualityProfileItem{{Name: "WEBDL-1080p", Qualities: []string{"WEBDL-1080p"}, Allowed: true}}
	other := c.QualityProfile.Create().SetName("Other 1080p").SetMediaKind(qualityprofile.MediaKindMovie).
		SetItems(items).SetCutoff("WEBDL-1080p").SaveX(ctx)

	h.expect(h.send("PUT", "/api/v1/slot-profiles/"+Slot, fmt.Sprintf(`{"profileId":%d}`, other.ID), owner), 200, "")
	if got := c.TitleSlot.GetX(ctx, m.TitleSlotID).QualityProfileID; got != other.ID {
		t.Fatalf("title slot profile after the slot link changed = %d, want %d", got, other.ID)
	}
	eval, err := moviework.LoadEvaluation(ctx, arr.Engine{}, c, testMovie(t, c, m.ID), evaluate.Interactive)
	if err != nil {
		t.Fatal(err)
	}
	if eval.Profile == nil || eval.Profile.ID != other.ID || !eval.Target.Monitored {
		t.Fatalf("evaluation profile = %+v, monitored %v", eval.Profile, eval.Target.Monitored)
	}

	// The TitleSlot and ItemSlot are what evaluation reads.
	third := c.QualityProfile.Create().SetName("Third 1080p").SetMediaKind(qualityprofile.MediaKindMovie).
		SetItems(items).SetCutoff("WEBDL-1080p").SaveX(ctx)
	c.TitleSlot.UpdateOneID(m.TitleSlotID).SetQualityProfileID(third.ID).ExecX(ctx)
	c.ItemSlot.UpdateOneID(m.ItemSlotID).SetMonitored(false).ExecX(ctx)
	if eval, err = moviework.LoadEvaluation(ctx, arr.Engine{}, c, testMovie(t, c, m.ID), evaluate.Interactive); err != nil {
		t.Fatal(err)
	}
	if eval.Profile == nil || eval.Profile.ID != third.ID || eval.Target.Monitored {
		t.Fatalf("evaluation profile = %+v, monitored %v", eval.Profile, eval.Target.Monitored)
	}
}

// newTestMovie creates a movie in the unified catalog as monitoring or
// adoption would. Slot defaults to Slot and Year to 2024. Without a
// Placement it is the monitored movie, in the default movie root.
func newTestMovie(t testing.TB, s *store.Store, in moviecatalog.MovieInput) *catalogrow.Movie {
	t.Helper()
	if in.Slot == "" {
		in.Slot = Slot
	}
	if in.Year == 0 {
		in.Year = 2024
	}
	var m *catalogrow.Movie
	if err := s.Transact(t.Context(), func(tx *store.Tx) (err error) {
		m, err = moviecatalog.CreateMovie(t.Context(), tx, in)
		return err
	}); err != nil {
		t.Fatalf("create movie %q: %v", in.Title, err)
	}
	return m
}

// addTestMovieFile records a file of a movie item in the catalog as an
// import would.
func addTestMovieFile(t testing.TB, s *store.Store, itemID int64, rootID, path string, size int64, source catalogfile.Source) *ent.CatalogFile {
	t.Helper()
	ctx := t.Context()
	var file *ent.CatalogFile
	if err := s.Transact(ctx, func(tx *store.Tx) (err error) {
		if file, err = moviecatalog.AddMovieFile(ctx, tx, itemID, moviecatalog.MovieFileInput{RootID: rootID, Path: path, SizeBytes: size, Source: source}); err != nil {
			return err
		}
		_, err = moviecatalog.MovieFilesChanged(ctx, tx, itemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return file
}

// testMovieFiles lists the catalog files of a movie item, or every movie
// file for 0.
func testMovieFiles(t testing.TB, s *store.Store, itemID int64) []catalogrow.MovieFile {
	t.Helper()
	var files []catalogrow.MovieFile
	var err error
	if itemID == 0 {
		files, err = catalogrow.MovieFiles(t.Context(), s.Catalog)
	} else {
		files, err = catalogrow.MovieFilesOf(t.Context(), s.Catalog, itemID)
	}
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// testMovie loads the catalog view of a movie item.
func testMovie(t testing.TB, client *ent.Client, itemID int64) *catalogrow.Movie {
	t.Helper()
	m, err := catalogrow.MovieByID(t.Context(), client, itemID)
	if err != nil {
		t.Fatal(err)
	}
	return m
}
