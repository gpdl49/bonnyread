package app

import (
	"fmt"
	"strings"
	"testing"
	"time"

	moviework "github.com/gpdl49/bonnyread/internal/kinds/movie"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/pcdtest"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
)

// A first publish of delay settings declares the extension schema, the pull
// of what was published materialises them, and a movie slot without its own
// delay profile falls back to its quality profile's (PRF-063, PRF-073).
func TestProfileDelaySettingsPublishAndFallback(t *testing.T) {
	schema, extension := pcdtest.Schema(t), pcdtest.Extension(t)
	previousSchema, previousExtension := pcdSchemaURL, pcdExtensionURL
	pcdSchemaURL, pcdExtensionURL = schema.URL(), extension.URL()
	t.Cleanup(func() { pcdSchemaURL, pcdExtensionURL = previousSchema, previousExtension })
	srv := pcdtest.Serve(t, nil, publishToken, false)

	h := openIdentityApp(t, nil)
	owner := cookieCredential(h.login())
	ctx := t.Context()
	client := h.core.store.Catalog
	local := client.PcdDatabase.Create().SetName("Local").SetShortName("local").SetKind(pcddatabase.KindLocal).SetWritable(true).SaveX(ctx).ID
	base := "/api/v1/profile-databases/" + fmt.Sprint(local)
	create := func(body string) int64 {
		w := h.send("POST", base+"/entities", body, owner)
		h.expect(w, 201, "")
		return decode[gen.ProfileEntityWrite](t, w).Entity.Id
	}
	delay := create(`{"kind":"delay_profile","doc":{"name":"Patient","protocol":{"preferred_protocol":"prefer_usenet"},"usenet_delay":10,"torrent_delay":20,
		"bypass":{"bypass_if_highest_quality":false,"bypass_if_above_custom_format_score":false},
		"delay_seconds":{"usenet":90,"torrent":null,"ddl":5},"slots[1080p]":true,"tags[anime]":true}}`)
	create(fmt.Sprintf(`{"kind":"quality_profile","doc":{"name":"HD","upgrades_allowed":false,"min_cf_score":0,"upgrade_until_score":0,"upgrade_score_increment":1,
		"delay_profile":%d,"items":[{"quality":"Bluray-1080p","enabled":true,"cutoff":true}]}}`, delay))

	body := fmt.Sprintf(`{"name":"Mine","shortName":"mine","repoUrl":%q,"accessToken":%q}`, srv.URL, publishToken)
	w := h.send("POST", base+"/publish-repository", body, owner)
	h.expect(w, 200, "")
	db := decode[gen.ProfileDatabase](t, w)
	if db.ProfilarrCompatible || !strings.Contains(srv.Show("main", "pcd.json"), extension.URL()) ||
		!strings.Contains(srv.Show("main", "ops/0.initial.sql"), "bx_delay_profile_seconds") {
		t.Fatalf("published = %+v\n%s", db, srv.Show("main", "pcd.json"))
	}

	row := client.QualityProfile.Query().Where(qualityprofile.Name("mine/HD"), qualityprofile.MediaKindEQ(qualityprofile.MediaKindMovie)).OnlyX(ctx)
	patient := client.DelayProfile.Query().Where(delayprofile.Name("mine/Patient")).OnlyX(ctx)
	if row.DelayProfileID == nil || *row.DelayProfileID != patient.ID {
		t.Fatalf("profile = %+v", row)
	}
	w = h.send("GET", fmt.Sprintf("/api/v1/quality-profiles/%d", row.ID), "", owner)
	h.expect(w, 200, "")
	if got := decode[gen.QualityProfile](t, w); got.DelayProfileId.MustGet() != patient.ID {
		t.Fatalf("response = %+v", got)
	}
	w = h.send("GET", fmt.Sprintf("/api/v1/delay-profiles/%d", patient.ID), "", owner)
	h.expect(w, 200, "")
	if got := decode[gen.DelayProfile](t, w); got.DdlDelaySeconds != 5 || got.UsenetDelaySeconds != 90 ||
		len(got.Tags) != 1 || len(got.AppliesToSlots) != 1 || len(got.Slots) != 0 {
		t.Fatalf("delay response = %+v", got)
	}

	policy, err := moviework.LoadDelayPolicy(ctx, client, "1080p", row)
	if err != nil || policy == nil || policy.UsenetDelay != 90*time.Second || policy.TorrentDelay != 0 {
		t.Fatalf("fallback = %+v, %v", policy, err)
	}
	for name, got := range map[string]func() (any, error){
		"another slot": func() (any, error) {
			p, err := moviework.LoadDelayPolicy(ctx, client, "2160p", row)
			return p != nil, err
		},
		"no profile": func() (any, error) {
			p, err := moviework.LoadDelayPolicy(ctx, client, "1080p", nil)
			return p != nil, err
		},
	} {
		if found, err := got(); err != nil || found != false {
			t.Fatalf("%s has a delay: %v %v", name, found, err)
		}
	}
	// The slot's own delay profile wins.
	override := client.DelayProfile.Create().SetName("Slot").SetUsenetDelaySeconds(7).SaveX(ctx)
	client.DelaySlot.Delete().Where(delayslot.SlotEQ("1080p")).ExecX(ctx)
	client.DelaySlot.Create().SetMediaKind(delayslot.MediaKindMovie).SetSlot("1080p").SetDelayProfileID(override.ID).SaveX(ctx)
	if policy, err = moviework.LoadDelayPolicy(ctx, client, "1080p", row); err != nil || policy.UsenetDelay != 7*time.Second {
		t.Fatalf("override = %+v, %v", policy, err)
	}
}
