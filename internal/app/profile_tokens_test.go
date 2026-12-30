package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/pcdtest"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
)

// TestProfileDatabasePrivateRepository links a repository that refuses
// anonymous access (PRF-007): without a token the link asks for one; with
// one the pull works. The token is never returned, audited or recorded in
// events (IAM-006).
func TestProfileDatabasePrivateRepository(t *testing.T) {
	schema := pcdtest.Schema(t)
	repo := pcdtest.NewRepo(t)
	repo.Commit("main", map[string]string{"pcd.json": pcdtest.Manifest(schema, "1.1.0"), "ops/0.base.sql": pcdAppOps})
	const token = "synthetic-pcd-token-not-a-secret"
	srv := pcdtest.Serve(t, repo, token, true)

	h := openIdentityApp(t, nil)
	owner := h.login()
	ctx := t.Context()

	anonymous := fmt.Sprintf(`{"name":"Private","shortName":"prv","repoUrl":%q}`, srv.URL)
	h.expect(h.send("POST", "/api/v1/profile-databases", anonymous, cookieCredential(owner)), 422, "token_required")
	wrong := fmt.Sprintf(`{"name":"Private","shortName":"prv","repoUrl":%q,"accessToken":"wrong-token-value"}`, srv.URL)
	h.expect(h.send("POST", "/api/v1/profile-databases", wrong, cookieCredential(owner)), 422, "token_required")

	body := fmt.Sprintf(`{"name":"Private","shortName":"prv","repoUrl":%q,"accessToken":%q,"gitAuthorName":"Bonnyread","gitAuthorEmail":"bot@example.test"}`, srv.URL, token)
	w := h.send("POST", "/api/v1/profile-databases", body, cookieCredential(owner))
	h.expect(w, 201, "")
	if strings.Contains(w.Body.String(), token) {
		t.Fatal("the link response contains the token")
	}
	db := decode[gen.ProfileDatabase](t, w)
	if !db.HasAccessToken || db.GitAuthorName.MustGet() != "Bonnyread" || db.GitAuthorEmail.MustGet() != "bot@example.test" {
		t.Fatalf("linked = %+v", db)
	}
	result, err := h.core.profileService().PullProfileDatabase(ctx, db.Id, pcdpull.TriggerLink, "")
	if err != nil || result.Status != pcdpull.StatusApplied || result.Stats.Added != 3 {
		t.Fatalf("pull = %+v, %v", result, err)
	}

	// Removing the token makes the next pull fail and record why.
	w = h.send("PATCH", fmt.Sprintf("/api/v1/profile-databases/%d", db.Id), `{"accessToken":""}`, cookieCredential(owner))
	h.expect(w, 200, "")
	if decode[gen.ProfileDatabase](t, w).HasAccessToken {
		t.Fatal("the token was not removed")
	}
	if _, err := h.core.profileService().PullProfileDatabase(ctx, db.Id, pcdpull.TriggerManual, ""); err != nil {
		t.Fatal(err)
	}

	w = h.send("GET", fmt.Sprintf("/api/v1/profile-databases/%d/events", db.Id), "", cookieCredential(owner))
	h.expect(w, 200, "")
	events := decode[gen.ProfileDatabaseEventPage](t, w)
	if len(events.Items) != 2 || events.Items[0].Type != gen.ProfileEventPullFailed || events.Items[1].Type != gen.ProfileEventApplied ||
		events.Items[0].PullId.IsNull() || events.Items[1].PullId.IsNull() {
		t.Fatalf("events = %+v", events)
	}
	if events.Items[0].Detail["error"] != "the repository needs an access token" {
		t.Fatalf("failure detail = %v", events.Items[0].Detail)
	}

	for _, action := range []string{"profile_database.linked", "profile_database.updated"} {
		entries := h.audit(action)
		if len(entries) != 1 {
			t.Fatalf("%s audits = %d", action, len(entries))
		}
		raw, _ := json.Marshal(entries[0])
		if strings.Contains(string(raw), token) {
			t.Fatalf("%s audit contains the token", action)
		}
	}
	h.expect(h.send("GET", "/api/v1/profile-databases/999/events", "", cookieCredential(owner)), 404, "not_found")
}
