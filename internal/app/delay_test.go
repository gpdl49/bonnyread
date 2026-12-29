package app

import (
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

func TestDelayProfileCRUDOverHTTP(t *testing.T) {
	h := openIdentityApp(t, nil)
	owner := cookieCredential(h.login())
	body := func(name string, usenet int) string {
		return fmt.Sprintf(`{"name":%q,"preferredProtocol":"usenet","usenetDelaySeconds":%d,"torrentDelaySeconds":0,
			"bypassIfHighestQuality":true,"bypassIfAboveScore":false,"bypassMinScore":0}`, name, usenet)
	}
	if list := decode[gen.DelayProfiles](t, h.send("GET", "/api/v1/delay-profiles", "", owner)); len(list.Items) != 0 {
		t.Fatalf("seeded delay profiles: %+v", list)
	}
	h.expect(h.send("POST", "/api/v1/delay-profiles", body("Hour", -1), owner), 400, "")
	w := h.send("POST", "/api/v1/delay-profiles", body("Hour", 3600), owner)
	h.expect(w, 201, "")
	created := decode[gen.DelayProfile](t, w)
	if w.Header().Get("ETag") != `"1"` || created.UsenetDelaySeconds != 3600 || !created.BypassIfHighestQuality || len(created.Slots) != 0 {
		t.Fatalf("created %+v", created)
	}
	h.expect(h.send("POST", "/api/v1/delay-profiles", body("Hour", 60), owner), 409, "conflict")

	route := fmt.Sprintf("/api/v1/delay-profiles/%d", created.Id)
	withMatch := func(method, etag, payload string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, route, strings.NewReader(payload))
		r.RemoteAddr = "127.0.0.1:50000"
		r.Header.Set("Origin", identityOrigin)
		if payload != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		r.Header.Set("If-Match", etag)
		r.AddCookie(owner.cookie)
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, r)
		return rec
	}
	h.expect(withMatch("PUT", `"9"`, body("Two hours", 7200)), 412, "precondition_failed")
	w = withMatch("PUT", `"1"`, body("Two hours", 7200))
	h.expect(w, 200, "")
	if updated := decode[gen.DelayProfile](t, w); updated.Version != 2 || updated.Name != "Two hours" {
		t.Fatalf("replaced %+v", updated)
	}

	h.expect(h.send("PUT", "/api/v1/delay-slots/1080p", fmt.Sprintf(`{"delayProfileId":%d}`, created.Id), owner), 200, "")
	h.expect(h.send("PUT", "/api/v1/delay-slots/1080p", `{"delayProfileId":999}`, owner), 422, "invalid_profile")
	slots := decode[gen.DelaySlots](t, h.send("GET", "/api/v1/delay-slots", "", owner))
	if len(slots.Items) != 1 || slots.Items[0].DelayProfileId.MustGet() != created.Id {
		t.Fatalf("slots %+v", slots)
	}
	got := decode[gen.DelayProfile](t, h.send("GET", route, "", owner))
	if !slices.Equal(got.Slots, []string{"1080p"}) {
		t.Fatalf("profile slots %+v", got.Slots)
	}
	h.expect(withMatch("DELETE", `"2"`, ""), 409, "profile_in_use")
	h.expect(h.send("PUT", "/api/v1/delay-slots/1080p", `{"delayProfileId":null}`, owner), 200, "")
	if slots := decode[gen.DelaySlots](t, h.send("GET", "/api/v1/delay-slots", "", owner)); len(slots.Items) != 0 {
		t.Fatalf("cleared slots %+v", slots)
	}
	h.expect(withMatch("DELETE", `"2"`, ""), 204, "")
	if events := h.audit("delay_profile.deleted"); len(events) != 1 {
		t.Fatalf("delete audit rows: %d", len(events))
	}

	// Viewers hold library:read but not profile:read.
	h.addUser("delay-viewer", user.RoleViewer)
	viewer := cookieCredential(h.loginAs("delay-viewer"))
	h.expect(h.send("GET", "/api/v1/delay-profiles", "", viewer), 403, "")
	h.expect(h.send("PUT", "/api/v1/delay-slots/1080p", `{"delayProfileId":null}`, viewer), 403, "")
	// An unknown movie has no decisions.
	h.expect(h.send("GET", "/api/v1/items/999/grab-decisions", "", owner), 404, "not_found")
}
