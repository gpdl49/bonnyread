package pcdstore

import (
	"slices"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotprofile"
)

// The extension schema's delay settings materialise into the delay profile
// and the quality profile rows, and a delay profile a bound quality profile
// uses counts as referenced (PRF-073).
func TestPcdMaterialiseDelaySettings(t *testing.T) {
	eachEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		s := openTestStore(t, ctx, t.TempDir(), config)
		db, err := s.LinkPcdDatabase(ctx, PcdLinkSpec{Name: "Synthetic", ShortName: "syn", RepoURL: "https://example.test/db"})
		pcdCheck(t, err)
		delay := func(name string, extra map[string]string) PcdPullDoc {
			fields := map[string]string{"protocol": `{"preferred_protocol":"prefer_usenet"}`, "usenet_delay": "10", "torrent_delay": "20"}
			for path, v := range extra {
				fields[path] = v
			}
			return refDoc(t, merge.AggregateDelayProfile, name, fields)
		}
		profile := func(delayRef string) PcdPullDoc {
			fields := map[string]string{"items": `[{"quality":"Bluray-1080p","enabled":true,"cutoff":true}]`, "upgrade_score_increment": "1"}
			if delayRef != "" {
				fields["delay_profile"] = delayRef
			}
			return refDoc(t, merge.AggregateQualityProfile, "HD", fields)
		}
		patient := delay("Patient", map[string]string{"delay_seconds": `{"usenet":90,"torrent":null,"ddl":5}`,
			"tags[anime]": "true", "slots[1080p]": "true"})
		rows := func() []*ent.QualityProfile {
			return s.Catalog.QualityProfile.Query().Where(qualityprofile.Name("syn/HD")).
				Order(ent.Asc(qualityprofile.FieldMediaKind)).AllX(ctx)
		}
		delayRow := func(name string) *ent.DelayProfile {
			return s.Catalog.DelayProfile.Query().Where(delayprofile.Name("syn/" + name)).OnlyX(ctx)
		}

		// The first pull creates the identities the reference needs.
		applyPull(t, s, db, "c1", nil, patient, delay("Quick", nil), profile(""))
		ids := map[string]int64{}
		for _, e := range s.Catalog.PcdEntity.Query().AllX(ctx) {
			ids[e.Name] = e.ID
		}
		applyPull(t, s, db, "c2", nil, patient, delay("Quick", nil), profile(itoa(ids["Patient"])))
		row := delayRow("Patient")
		if row.UsenetDelaySeconds != 90 || row.TorrentDelaySeconds != 0 || row.DdlDelaySeconds != 5 ||
			!slices.Equal(row.Tags, []string{"anime"}) || !slices.Equal(row.Slots, []string{"1080p"}) {
			t.Fatalf("patient = %+v", row)
		}
		if quick := delayRow("Quick"); quick.UsenetDelaySeconds != 600 || quick.TorrentDelaySeconds != 1200 || quick.DdlDelaySeconds != 0 {
			t.Fatalf("quick = %+v", quick)
		}
		profiles := rows()
		if len(profiles) != 2 || profiles[0].DelayProfileID == nil || *profiles[0].DelayProfileID != row.ID || *profiles[1].DelayProfileID != row.ID {
			t.Fatalf("profiles = %+v", profiles)
		}
		version := profiles[0].Version

		// A changed delay moves the version of the profiles that use it.
		applyPull(t, s, db, "c3", nil, delay("Patient", map[string]string{"delay_seconds": `{"usenet":30,"torrent":1,"ddl":0}`}),
			delay("Quick", nil), profile(itoa(ids["Patient"])))
		if row = delayRow("Patient"); row.UsenetDelaySeconds != 30 || len(row.Tags) != 0 || len(row.Slots) != 0 {
			t.Fatalf("changed = %+v", row)
		}
		if profiles = rows(); profiles[0].Version <= version {
			t.Fatalf("version = %d, was %d", profiles[0].Version, version)
		}

		// Unbound, the reference does not keep the database in use; bound, it
		// does, and an unlink moves both to Local.
		referenced := func() bool {
			var out bool
			pcdCheck(t, s.Transact(ctx, func(tx *store.Tx) error {
				var err error
				out, err = s.pcdReferenced(ctx, tx, tx.Catalog.PcdEntity.GetX(ctx, ids["Patient"]))
				return err
			}))
			return out
		}
		if referenced() {
			t.Fatal("an unbound profile counts as a referrer")
		}
		movie := s.Catalog.QualityProfile.Query().Where(qualityprofile.Name("syn/HD"),
			qualityprofile.MediaKindEQ(qualityprofile.MediaKindMovie)).OnlyX(ctx)
		s.Catalog.SlotProfile.Delete().ExecX(ctx)
		s.Catalog.SlotProfile.Create().SetMediaKind(slotprofile.MediaKindMovie).SetSlot("1080p").SetQualityProfileID(movie.ID).SaveX(ctx)
		if !referenced() {
			t.Fatal("a bound profile does not count as a referrer")
		}

		// Upstream drops the link and the delay profile together: the row goes.
		applyPull(t, s, db, "c4", nil, delay("Quick", nil), profile(""))
		if s.Catalog.DelayProfile.Query().Where(delayprofile.Name("syn/Patient")).ExistX(ctx) {
			t.Fatal("the removed delay profile stayed")
		}
		for _, p := range rows() {
			if p.DelayProfileID != nil {
				t.Fatalf("profile keeps a delay profile: %+v", p)
			}
		}

		applyPull(t, s, db, "c5", nil, delay("Quick", nil), profile(""))
		for _, e := range s.Catalog.PcdEntity.Query().AllX(ctx) {
			ids[e.Name] = e.ID
		}
		applyPull(t, s, db, "c6", nil, delay("Quick", nil), profile(itoa(ids["Quick"])))
		s.Catalog.PcdDatabase.Create().SetName("Local").SetShortName("local").SetKind(pcddatabase.KindLocal).SetWritable(true).SaveX(ctx)
		_, err = s.UnlinkPcdDatabase(ctx, db, true)
		pcdCheck(t, err)
		local := s.Catalog.PcdDatabase.Query().Where(pcddatabase.KindEQ(pcddatabase.KindLocal)).OnlyX(ctx)
		clone := s.Catalog.DelayProfile.Query().Where(delayprofile.Name(local.ShortName + "/Quick")).OnlyX(ctx)
		link := s.Catalog.SlotProfile.Query().OnlyX(ctx)
		moved := s.Catalog.QualityProfile.GetX(ctx, link.QualityProfileID)
		if moved.DelayProfileID == nil || *moved.DelayProfileID != clone.ID {
			t.Fatalf("moved profile = %+v, delay %d", moved, clone.ID)
		}
	})
}
