package pcdstore

import (
	"errors"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformat"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/profilescore"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// PRF-013: an unused database unlinks outright; a used one is refused with
// its referrers, or moves its in-use entities (with their closure) to
// Local and repoints the slot and the local profile's score in one
// transaction.
func TestPcdUnlink(t *testing.T) {
	eachEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		s := openTestStore(t, ctx, t.TempDir(), config)
		local := s.Catalog.PcdDatabase.Create().SetName("Local").SetShortName("local").SetKind(pcddatabase.KindLocal).SetWritable(true).SaveX(ctx).ID

		// An unused database unlinks outright.
		spare, err := s.LinkPcdDatabase(ctx, PcdLinkSpec{Name: "Spare", ShortName: "spr", RepoURL: "https://example.test/spare"})
		pcdCheck(t, err)
		applyPull(t, s, spare, "s1", nil, refDoc(t, merge.AggregateCustomFormat, "Lonely", map[string]string{"include_in_rename": "false"}))
		if res, err := s.UnlinkPcdDatabase(ctx, spare, false); err != nil || len(res.Moved) != 0 {
			t.Fatalf("unused unlink = %+v, %v", res, err)
		}
		if s.Catalog.PcdDatabase.Query().Where(pcddatabase.ID(spare)).ExistX(ctx) || s.Catalog.CustomFormat.Query().Where(customformat.Name("spr/Lonely")).ExistX(ctx) {
			t.Fatal("unused unlink left rows behind")
		}

		db, err := s.LinkPcdDatabase(ctx, PcdLinkSpec{Name: "Synthetic", ShortName: "syn", RepoURL: "https://example.test/db"})
		pcdCheck(t, err)
		regex := refDoc(t, merge.AggregateRegex, "HDR10", map[string]string{"pattern": `"\\bHDR10\\b"`})
		hdr := refDoc(t, merge.AggregateCustomFormat, "HDR", map[string]string{"include_in_rename": "true",
			"conditions[HDR10]": `{"type":"release_title","domain":"*","negate":false,"required":true,"regex":{regex:HDR10}}`})
		scored := refDoc(t, merge.AggregateCustomFormat, "Scored", map[string]string{"include_in_rename": "false"})
		unused := refDoc(t, merge.AggregateCustomFormat, "Unused", map[string]string{"include_in_rename": "false"})
		profile := refDoc(t, merge.AggregateQualityProfile, "1080p", map[string]string{
			"items": `[{"quality":"Bluray-1080p","enabled":true,"cutoff":true}]`, "upgrades_allowed": "true", "min_cf_score": "0",
			"upgrade_until_score": "400", "upgrade_score_increment": "1", "scores[{custom_format:HDR}][*]": "100",
		})
		applyPull(t, s, db, "c1", nil, regex, hdr, scored, unused, profile)
		ids := map[string]int64{}
		for _, e := range s.Catalog.PcdEntity.Query().Where(pcdentity.DatabaseID(db)).AllX(ctx) {
			ids[e.Name] = e.ID
		}
		qp := s.Catalog.QualityProfile.Query().Where(qualityprofile.PcdEntityID(ids["1080p"]), qualityprofile.MediaKindEQ(qualityprofile.MediaKindMovie)).OnlyX(ctx)
		pcdCheck(t, s.Catalog.SlotProfile.Create().SetMediaKind("movie").SetSlot("default").SetQualityProfileID(qp.ID).Exec(ctx))
		tvQP := s.Catalog.QualityProfile.Query().Where(qualityprofile.PcdEntityID(ids["1080p"]), qualityprofile.MediaKindEQ(qualityprofile.MediaKindTv)).OnlyX(ctx)
		pcdCheck(t, s.Catalog.SlotProfile.Create().SetMediaKind("tv").SetSlot("tv-hd").SetQualityProfileID(tvQP.ID).Exec(ctx))
		mine := s.Catalog.QualityProfile.Create().SetName("Mine").SetItems([]model.QualityProfileItem{{Name: "Bluray-1080p", Qualities: []string{"Bluray-1080p"}, Allowed: true}}).
			SetCutoff("Bluray-1080p").SaveX(ctx)
		scoredRow := s.Catalog.CustomFormat.Query().Where(customformat.PcdEntityID(ids["Scored"])).OnlyX(ctx)
		pcdCheck(t, s.Catalog.ProfileScore.Create().SetQualityProfileID(mine.ID).SetCustomFormatID(scoredRow.ID).SetScore(3).Exec(ctx))
		// Local already has an HDR format, so the clone is renamed.
		_, err = (pcdFixture{store: s, database: local}).createLocal(t, PcdLocalCreate{Kind: merge.AggregateCustomFormat,
			Doc: pcdDoc(t, map[string]string{"name": `"HDR"`, "include_in_rename": "false"})})
		pcdCheck(t, err)

		var inUse *ErrPcdDatabaseInUse
		if _, err := s.UnlinkPcdDatabase(ctx, db, false); !errors.As(err, &inUse) || len(inUse.Referrers) != 2 {
			t.Fatalf("in-use unlink = %v", err)
		}
		if _, err := s.UnlinkPcdDatabase(ctx, local, true); !errors.Is(err, ErrPcdUnsupported) {
			t.Fatalf("Local unlink = %v", err)
		}

		res, err := s.UnlinkPcdDatabase(ctx, db, true)
		pcdCheck(t, err)
		moved := map[string]PcdMovedEntity{}
		for _, m := range res.Moved {
			moved[m.Name] = m
		}
		// The profile, its scored format and that format's regex, plus the
		// format a local profile scores; not the unused one.
		if len(res.Moved) != 4 || moved["HDR (2)"].From != ids["HDR"] || moved["HDR10"].From != ids["HDR10"] || moved["Scored"].From != ids["Scored"] {
			t.Fatalf("moved = %+v", res.Moved)
		}
		if s.Catalog.PcdDatabase.Query().Where(pcddatabase.ID(db)).ExistX(ctx) || s.Catalog.PcdEntity.Query().Where(pcdentity.DatabaseID(db)).ExistX(ctx) {
			t.Fatal("the database or its entities remain")
		}
		// The clone references the cloned format and regex, by their new ids.
		clone := readState(t, s, moved["1080p"].To)
		if clone.Create == nil || clone.Create.Patch.Layer != merge.LayerDraft || clone.Create.Doc[merge.ScorePath(moved["HDR (2)"].To, "*").String()] != pcdValue(t, "100") {
			t.Fatalf("profile clone = %+v", clone.Create)
		}
		hdrClone := readState(t, s, moved["HDR (2)"].To)
		if hdrClone.Create.Doc["conditions[HDR10]"] != pcdValue(t, `{"type":"release_title","domain":"*","negate":false,"required":true,"regex":`+itoa(moved["HDR10"].To)+`}`) {
			t.Fatalf("format clone = %v", hdrClone.Create.Doc)
		}
		// The slot and the local profile's score point at the clones' rows.
		slot := s.Catalog.SlotProfile.Query().Where(slotprofile.Slot("default")).OnlyX(ctx)
		newQP := s.Catalog.QualityProfile.Query().Where(qualityprofile.PcdEntityID(moved["1080p"].To), qualityprofile.MediaKindEQ(qualityprofile.MediaKindMovie)).OnlyX(ctx)
		if slot.QualityProfileID != newQP.ID || newQP.Name != "local/1080p" {
			t.Fatalf("slot profile = %d (%s), want %d", slot.QualityProfileID, newQP.Name, newQP.ID)
		}
		// The TV link moves to the clone's TV row.
		tvSlot := s.Catalog.SlotProfile.Query().Where(slotprofile.Slot("tv-hd")).OnlyX(ctx)
		if row := s.Catalog.QualityProfile.GetX(ctx, tvSlot.QualityProfileID); row.MediaKind != qualityprofile.MediaKindTv || *row.PcdEntityID != moved["1080p"].To {
			t.Fatalf("tv slot profile = %+v", row)
		}
		score := s.Catalog.ProfileScore.Query().Where(profilescore.QualityProfileID(mine.ID)).OnlyX(ctx)
		if s.Catalog.CustomFormat.GetX(ctx, score.CustomFormatID).PcdEntityID == nil ||
			*s.Catalog.CustomFormat.GetX(ctx, score.CustomFormatID).PcdEntityID != moved["Scored"].To {
			t.Fatal("the local profile's score was not repointed")
		}
		if s.Catalog.CustomFormat.Query().Where(customformat.Name("syn/Unused")).ExistX(ctx) {
			t.Fatal("the unused format's row remains")
		}
	})
}
