package app

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/pcdtest"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

const pcdAppOps = `
INSERT INTO regular_expressions (name, pattern) VALUES ('x265', '\b(x265|HEVC)\b');
INSERT INTO custom_formats (name, include_in_rename) VALUES ('x265', 0);
INSERT INTO custom_format_conditions (custom_format_name, name, type, arr_type, negate, required) VALUES ('x265', 'x265', 'release_title', 'all', 0, 0);
INSERT INTO condition_patterns VALUES ('x265', 'x265', 'x265');
INSERT INTO quality_profiles (name, upgrade_score_increment) VALUES ('1080p', 1);
INSERT INTO quality_profile_qualities (quality_profile_name, quality_name, position, enabled, upgrade_until) VALUES ('1080p', 'Bluray-1080p', 0, 1, 1);
INSERT INTO quality_profile_custom_formats VALUES ('1080p', 'x265', 'all', -100);
`

// TestProfileDatabaseLinkAndPullOverHTTP links a local git repository,
// runs the queued pull inline and reads the result through the API.
func TestProfileDatabaseLinkAndPullOverHTTP(t *testing.T) {
	schema := pcdtest.Schema(t)
	repo := pcdtest.NewRepo(t)
	c1 := repo.Commit("v2", map[string]string{"pcd.json": pcdtest.Manifest(schema, "1.1.0"), "ops/0.base.sql": pcdAppOps})

	h := openIdentityApp(t, nil)
	owner := h.login()
	ctx := t.Context()

	body := fmt.Sprintf(`{"name":"Synthetic","shortName":"syn","repoUrl":%q,"branch":"v2","strategy":"ask"}`, repo.URL())
	w := h.send("POST", "/api/v1/profile-databases", body, cookieCredential(owner))
	h.expect(w, 201, "")
	db := decode[gen.ProfileDatabase](t, w)
	if db.Branch != "v2" || db.Strategy != "ask" || db.Health != "ok" || !db.PinnedCommit.IsNull() {
		t.Fatalf("linked = %+v", db)
	}
	if len(h.audit("profile_database.linked")) != 1 {
		t.Fatal("link was not audited")
	}
	h.expect(h.send("POST", "/api/v1/profile-databases", body, cookieCredential(owner)), 409, "conflict")
	h.expect(h.send("POST", "/api/v1/profile-databases", `{"name":"X","shortName":"x","repoUrl":"http://example.test/x"}`, cookieCredential(owner)), 422, "invalid_repository")
	h.expect(h.send("POST", "/api/v1/profile-databases", fmt.Sprintf(`{"name":"X","shortName":"x","repoUrl":%q,"branch":"nope"}`, repo.URL()), cookieCredential(owner)), 422, "invalid_repository")

	// A member cannot link.
	h.addUser("member", user.RoleViewer)
	member := h.loginAs("member")
	h.expect(h.send("POST", "/api/v1/profile-databases", body, cookieCredential(member)), 403, "")

	// Run the queued link job's pull inline.
	result, err := h.core.profileService().PullProfileDatabase(ctx, db.Id, pcdpull.TriggerLink, "")
	if err != nil || result.Status != pcdpull.StatusApplied || result.Stats.Added != 3 {
		t.Fatalf("pull = %+v, %v", result, err)
	}
	w = h.send("GET", fmt.Sprintf("/api/v1/profile-databases/%d", db.Id), "", cookieCredential(owner))
	h.expect(w, 200, "")
	db = decode[gen.ProfileDatabase](t, w)
	if db.PinnedCommit.MustGet() != c1 || db.RemoteHead.MustGet() != c1 || db.SchemaVersion.MustGet() != "1.1.0" || db.EntityCount != 3 {
		t.Fatalf("pulled = %+v", db)
	}

	// A broken op blocks the next pull and keeps the pin.
	c2 := repo.Commit("v2", map[string]string{"pcd.json": pcdtest.Manifest(schema, "1.1.0"), "ops/0.base.sql": pcdAppOps, "ops/1.bad.sql": "UPDATE nope SET x = 1;"})
	if _, err := h.core.profileService().PullProfileDatabase(ctx, db.Id, pcdpull.TriggerManual, c2); err != nil {
		t.Fatal(err)
	}
	row := h.core.store.Catalog.PcdDatabase.GetX(ctx, db.Id)
	if row.Health != pcddatabase.HealthUpdateBlocked || *row.PinnedCommit != c1 {
		t.Fatalf("blocked = %+v", row)
	}
	w = h.send("GET", fmt.Sprintf("/api/v1/profile-databases/%d/pulls?limit=1", db.Id), "", cookieCredential(owner))
	h.expect(w, 200, "")
	pulls := decode[gen.ProfileDatabasePullPage](t, w)
	if len(pulls.Items) != 1 || pulls.Items[0].Status != "blocked" || pulls.Items[0].File.MustGet() != "ops/1.bad.sql" || pulls.NextCursor.IsNull() {
		t.Fatalf("pulls = %+v", pulls)
	}
	w = h.send("GET", fmt.Sprintf("/api/v1/profile-databases/%d/pulls?cursor=%s", db.Id, pulls.NextCursor.MustGet()), "", cookieCredential(owner))
	h.expect(w, 200, "")
	if rest := decode[gen.ProfileDatabasePullPage](t, w); len(rest.Items) != 1 || rest.Items[0].Status != "applied" || rest.Items[0].Added != 3 {
		t.Fatalf("older pulls = %+v", rest)
	}

	// Settings, then queue a pull and a check.
	w = h.send("PATCH", fmt.Sprintf("/api/v1/profile-databases/%d", db.Id), `{"updatePolicy":"notify","checkIntervalMin":30,"strategy":"override"}`, cookieCredential(owner))
	h.expect(w, 200, "")
	if got := decode[gen.ProfileDatabase](t, w); got.UpdatePolicy != "notify" || got.CheckIntervalMin != 30 || got.Strategy != "override" {
		t.Fatalf("settings = %+v", got)
	}
	h.expect(h.send("POST", fmt.Sprintf("/api/v1/profile-databases/%d/update", db.Id), fmt.Sprintf(`{"commit":%q}`, c1), cookieCredential(owner)), 202, "")
	h.expect(h.send("POST", fmt.Sprintf("/api/v1/profile-databases/%d/check", db.Id), "", cookieCredential(owner)), 202, "")
	jobs, err := h.core.store.Queue.JobList(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	queued := 0
	for _, job := range jobs.Jobs {
		if job.Kind == "pcd_sync" {
			var args profiles.SyncArgs
			_ = json.Unmarshal(job.EncodedArgs, &args)
			if args.DatabaseID == db.Id {
				queued++
			}
		}
	}
	// The link job is still queued in this test, so the later requests
	// were absorbed by it (one git job per database).
	if queued != 1 {
		t.Fatalf("queued pcd_sync jobs = %d", queued)
	}
	if n := len(h.audit("profile_database.pull_queued")); n != 1 {
		t.Fatalf("pull audits = %d", n)
	}
	for _, e := range h.audit("profile_database.updated") {
		if e.Outcome != auditevent.OutcomeOk {
			t.Fatalf("audit = %+v", e)
		}
	}

	// The schedule finds notify databases due for a check.
	due, err := h.core.pcdRepository().PcdDatabasesDue(ctx, row.CheckedAt.AddDate(0, 0, 1))
	if err != nil || len(due) != 1 {
		t.Fatalf("due = %v, %v", due, err)
	}
	if err := h.core.profileService().CheckProfileDatabase(ctx, db.Id); err != nil {
		t.Fatal(err)
	}
	if row := h.core.store.Catalog.PcdDatabase.GetX(ctx, db.Id); *row.RemoteHead != c2 || *row.PinnedCommit != c1 {
		t.Fatalf("notify check = %+v", row)
	}
	h.expect(h.send("GET", "/api/v1/profile-databases/999", "", cookieCredential(owner)), 404, "not_found")
}
