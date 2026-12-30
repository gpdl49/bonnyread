package pcdstore

import (
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
)

// Materialiser fidelity: only_* delay modes and the kindless HDTV-480p.
func TestPcdMaterialiseFidelity(t *testing.T) {
	eachEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		s := openTestStore(t, ctx, t.TempDir(), config)
		db, err := s.LinkPcdDatabase(ctx, PcdLinkSpec{Name: "Synthetic", ShortName: "syn", RepoURL: "https://example.test/db"})
		pcdCheck(t, err)
		delay := func(name, protocol string) PcdPullDoc {
			return refDoc(t, merge.AggregateDelayProfile, name, map[string]string{
				"protocol": `{"preferred_protocol":"` + protocol + `"}`, "usenet_delay": "10", "torrent_delay": "20",
			})
		}
		// The upgrade_until item is HDTV-480p alone: the nearest better
		// allowed item becomes the cutoff.
		items := `[{"quality":"WEBDL-1080p","enabled":true,"cutoff":false},{"quality":"HDTV-720p","enabled":false,"cutoff":false},` +
			`{"quality":"WEBDL-720p","enabled":true,"cutoff":false},{"quality":"HDTV-480p","enabled":true,"cutoff":true},` +
			`{"quality":"SDTV","enabled":true,"cutoff":false}]`
		profile := refDoc(t, merge.AggregateQualityProfile, "SD", map[string]string{"items": items, "upgrade_score_increment": "1", "upgrades_allowed": "true"})
		applyPull(t, s, db, "c1", nil, delay("OnlyTorrent", "only_torrent"), delay("OnlyUsenet", "only_usenet"), delay("Prefer", "prefer_torrent"), profile)

		for name, want := range map[string]struct {
			protocol delayprofile.PreferredProtocol
			only     bool
		}{
			"syn/OnlyTorrent": {delayprofile.PreferredProtocolTorrent, true},
			"syn/OnlyUsenet":  {delayprofile.PreferredProtocolUsenet, true},
			"syn/Prefer":      {delayprofile.PreferredProtocolTorrent, false},
		} {
			row := s.Catalog.DelayProfile.Query().Where(delayprofile.Name(name)).OnlyX(ctx)
			if row.PreferredProtocol != want.protocol || row.OnlyProtocol != want.only {
				t.Fatalf("%s = %s only=%v", name, row.PreferredProtocol, row.OnlyProtocol)
			}
		}
		for _, e := range s.Catalog.PcdEntity.Query().AllX(ctx) {
			for _, p := range e.Problems {
				if p.Code == "unknown_value" || p.Code == "materialise_unsupported_value" {
					t.Fatalf("%s has problem %+v", e.Name, p)
				}
			}
		}
		qp := s.Catalog.QualityProfile.Query().Where(qualityprofile.Name("syn/SD"), qualityprofile.MediaKindEQ(qualityprofile.MediaKindMovie)).OnlyX(ctx)
		if qp.Cutoff != "WEBDL-720p" || len(qp.Items) != 4 {
			t.Fatalf("profile = cutoff %q items %+v", qp.Cutoff, qp.Items)
		}
		// The same profile materialises for TV under the same name (PRF-085).
		tv := s.Catalog.QualityProfile.Query().Where(qualityprofile.Name("syn/SD"), qualityprofile.MediaKindEQ(qualityprofile.MediaKindTv)).OnlyX(ctx)
		if *tv.PcdEntityID != *qp.PcdEntityID || tv.Cutoff != qp.Cutoff || len(tv.Items) != 4 || tv.Origin != qualityprofile.OriginUpstream {
			t.Fatalf("tv profile = %+v", tv)
		}
	})
}
