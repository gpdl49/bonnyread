package app

import (
	"fmt"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// TestMediaSettingsPropersOverHTTP checks the per-kind propers_repacks
// setting (EVL-068): defaults, writes, validation, permission and the value
// evaluation reads.
func TestMediaSettingsPropersOverHTTP(t *testing.T) {
	h := openIdentityApp(t, nil)
	owner := cookieCredential(h.login())
	ctx := t.Context()
	list := decode[gen.MediaSettingsList](t, h.send("GET", "/api/v1/settings/media", "", owner))
	if len(list.Items) != 2 || list.Items[0].MediaKind != gen.LibraryMediaKindMovie || list.Items[1].MediaKind != gen.LibraryMediaKindTv {
		t.Fatalf("defaults %+v", list.Items)
	}
	for _, item := range list.Items {
		if item.PropersRepacks != gen.PreferAndUpgrade || item.Version != 0 {
			t.Fatalf("default %+v", item)
		}
	}
	h.expect(h.send("PUT", "/api/v1/settings/media/music", `{"propersRepacks":"doNotPrefer"}`, owner), 400, "")
	h.expect(h.send("PUT", "/api/v1/settings/media/tv", `{"propersRepacks":"sometimes"}`, owner), 400, "")
	w := h.send("PUT", "/api/v1/settings/media/tv", `{"propersRepacks":"doNotUpgrade"}`, owner)
	h.expect(w, 200, "")
	if got := decode[gen.MediaSettings](t, w); got.PropersRepacks != gen.DoNotUpgrade || got.Version != 1 {
		t.Fatalf("saved %+v", got)
	}
	w = h.send("PUT", "/api/v1/settings/media/tv", `{"propersRepacks":"doNotPrefer"}`, owner)
	if got := decode[gen.MediaSettings](t, w); got.PropersRepacks != gen.DoNotPrefer || got.Version != 2 {
		t.Fatalf("replaced %+v", got)
	}
	if events := h.audit("media_settings.updated"); len(events) != 2 {
		t.Fatalf("audit rows: %d", len(events))
	}
	catalog := h.core.store.Catalog
	if propers, err := profiles.LoadPropers(ctx, catalog, mediasettings.MediaKindTv); err != nil || propers != evaluate.DoNotPrefer {
		t.Fatalf("tv propers = %q %v", propers, err)
	}
	if propers, err := profiles.LoadPropers(ctx, catalog, mediasettings.MediaKindMovie); err != nil || propers != evaluate.PreferAndUpgrade {
		t.Fatalf("movie propers = %q %v", propers, err)
	}

	h.addUser("media-viewer", user.RoleViewer)
	viewer := cookieCredential(h.loginAs("media-viewer"))
	h.expect(h.send("GET", "/api/v1/settings/media", "", viewer), 403, "")
	h.expect(h.send("PUT", "/api/v1/settings/media/movie", `{"propersRepacks":"doNotPrefer"}`, viewer), 403, "")
}

// TestTVDelaySlotsAndEvaluationOptions checks the TV slot delay link
// (EVL-073, PRF-073), the placement override taking precedence, and the TV
// evaluation options: propers from the TV setting, the anime flag from the
// series type and the preferred protocol from the delay profile.
func TestTVDelaySlotsAndEvaluationOptions(t *testing.T) {
	h := openIdentityApp(t, nil)
	owner := cookieCredential(h.login())
	ctx := t.Context()
	catalog := h.core.store.Catalog
	if err := catalog.SlotDefinition.Create().SetID(tv.MonitoringSlotID).SetName("HD").SetMediaKind(slotdefinition.MediaKindTv).
		SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("tv").SetDiscriminator("HD").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	profile := func(name, preferred string) gen.DelayProfile {
		w := h.send("POST", "/api/v1/delay-profiles", fmt.Sprintf(`{"name":%q,"preferredProtocol":%q,"usenetDelaySeconds":600,
			"torrentDelaySeconds":1200,"bypassIfHighestQuality":false,"bypassIfAboveScore":false,"bypassMinScore":0}`, name, preferred), owner)
		h.expect(w, 201, "")
		return decode[gen.DelayProfile](t, w)
	}
	slotProfile, override := profile("Slot", "usenet"), profile("Override", "torrent")

	list := decode[gen.TVDelaySlots](t, h.send("GET", "/api/v1/tv-delay-slots", "", owner))
	if len(list.Items) != 1 || list.Items[0].Slot != "HD" || !list.Items[0].DelayProfileId.IsNull() {
		t.Fatalf("unlinked %+v", list.Items)
	}
	route := "/api/v1/tv-delay-slots/" + tv.MonitoringSlotID
	h.expect(h.send("PUT", "/api/v1/tv-delay-slots/nope", `{"delayProfileId":null}`, owner), 404, "not_found")
	h.expect(h.send("PUT", route, `{"delayProfileId":999}`, owner), 422, "invalid_profile")
	w := h.send("PUT", route, fmt.Sprintf(`{"delayProfileId":%d}`, slotProfile.Id), owner)
	h.expect(w, 200, "")
	if got := decode[gen.TVDelaySlot](t, w); got.DelayProfileId.MustGet() != slotProfile.Id || got.DelayProfileName.MustGet() != "Slot" {
		t.Fatalf("linked %+v", got)
	}
	// Movie slot links are listed separately.
	if movie := decode[gen.DelaySlots](t, h.send("GET", "/api/v1/delay-slots", "", owner)); len(movie.Items) != 0 {
		t.Fatalf("movie slots %+v", movie.Items)
	}
	h.expect(h.send("PUT", "/api/v1/settings/media/tv", `{"propersRepacks":"doNotUpgrade"}`, owner), 200, "")

	placement := &ent.TitleSlot{SlotDefinitionID: tv.MonitoringSlotID,
		Edges: ent.TitleSlotEdges{Title: &ent.Title{SeriesType: new(title.SeriesTypeAnime)}}}
	now := time.Now()
	options, err := tv.EpisodeEvaluationOptions(ctx, catalog, placement, now)
	if err != nil || options.Propers != evaluate.DoNotUpgrade || !options.Anime || options.PreferTorrent {
		t.Fatalf("slot options %+v %v", options, err)
	}
	policy, err := tv.LoadDelayPolicy(ctx, catalog, placement)
	if err != nil || policy == nil || policy.UsenetDelay != 10*time.Minute || policy.TorrentDelay != 20*time.Minute {
		t.Fatalf("slot policy %+v %v", policy, err)
	}
	placement.DelayProfileOverrideID = &override.Id
	placement.Edges.Title.SeriesType = new(title.SeriesTypeStandard)
	if options, err = tv.EpisodeEvaluationOptions(ctx, catalog, placement, now); err != nil || options.Anime || !options.PreferTorrent {
		t.Fatalf("override options %+v %v", options, err)
	}

	h.expect(h.send("PUT", route, `{"delayProfileId":null}`, owner), 200, "")
	placement.DelayProfileOverrideID = nil
	if policy, err := tv.LoadDelayPolicy(ctx, catalog, placement); err != nil || policy != nil {
		t.Fatalf("cleared policy %+v %v", policy, err)
	}
	if events := h.audit("delay_slot.updated"); len(events) != 2 {
		t.Fatalf("audit rows: %d", len(events))
	}
}
