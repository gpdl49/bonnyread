package app

import (
	"fmt"
	"testing"

	"github.com/gpdl49/bonnyread/internal/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/store"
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
	eval, err := loadMovieEvaluation(ctx, c, m, evaluate.Interactive)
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
	if eval, err = loadMovieEvaluation(ctx, c, m, evaluate.Interactive); err != nil {
		t.Fatal(err)
	}
	if eval.profile == nil || eval.profile.ID != third.ID || eval.target.Monitored {
		t.Fatalf("evaluation profile = %+v, monitored %v", eval.profile, eval.target.Monitored)
	}
}
