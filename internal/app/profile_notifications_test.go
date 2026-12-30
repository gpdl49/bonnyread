package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/pcdtest"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

func profileNotifications(t *testing.T, h *identityHarness, kind string) []gen.NotificationProfileData {
	t.Helper()
	var out []gen.NotificationProfileData
	for _, row := range h.core.store.Catalog.Event.Query().Where(event.TypeEQ(kind)).Order(ent.Asc(event.FieldID)).AllX(t.Context()) {
		var source contract.Source
		var data gen.NotificationProfileData
		if err := json.Unmarshal(row.Data, &source); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(source.Data, &data); err != nil {
			t.Fatal(err)
		}
		if source.Subject.Kind != profiles.ProfileDatabaseTarget || source.Subject.ID != data.DatabaseId || data.DatabaseName != "Synthetic" {
			t.Fatalf("source = %+v, data = %+v", source, data)
		}
		out = append(out, data)
	}
	return out
}

// TestProfilePullNotifications checks that a blocked update notifies once
// per blocked spell and a conflict once when it becomes pending (PRF-109).
func TestProfilePullNotifications(t *testing.T) {
	schema := pcdtest.Schema(t)
	repo := pcdtest.NewRepo(t)
	files := func(extra ...string) map[string]string {
		out := map[string]string{"pcd.json": pcdtest.Manifest(schema, "1.1.0"), "ops/0.base.sql": pcdAppOps}
		for i, sql := range extra {
			out[fmt.Sprintf("ops/%d.more.sql", i+1)] = sql
		}
		return out
	}
	repo.Commit("v2", files())

	h := openIdentityApp(t, nil)
	owner := cookieCredential(h.login())
	ctx := t.Context()
	w := h.send("POST", "/api/v1/profile-databases",
		fmt.Sprintf(`{"name":"Synthetic","shortName":"syn","repoUrl":%q,"branch":"v2","strategy":"ask"}`, repo.URL()), owner)
	h.expect(w, 201, "")
	db := decode[gen.ProfileDatabase](t, w).Id
	pull := func(commit string) {
		t.Helper()
		if _, err := h.core.profileService().PullProfileDatabase(ctx, db, pcdpull.TriggerManual, commit); err != nil {
			t.Fatal(err)
		}
	}
	pull("")

	bad := repo.Commit("v2", files("UPDATE nope SET x = 1;"))
	pull(bad)
	pull(bad)
	// A fetch failure in between does not end the blocked spell.
	if err := h.core.profileService().RecordPullFailure(ctx, "syn", pcdstore.PcdPullFailure{DatabaseID: db, Trigger: pcdpull.TriggerSchedule, Error: "offline"}, h.clock); err != nil {
		t.Fatal(err)
	}
	pull(bad)
	blocked := profileNotifications(t, h, contract.ProfileUpdateBlocked)
	if len(blocked) != 1 || *blocked[0].Reason != "operation_failed" || *blocked[0].File != "ops/1.more.sql" || *blocked[0].Commit != bad {
		t.Fatalf("blocked = %+v", blocked)
	}

	// A local edit, then an upstream change of the same field.
	profile := entityIDByName(t, h, db, "1080p")
	w = h.send("GET", fmt.Sprintf("/api/v1/profile-entities/%d", profile), "", owner)
	h.expect(w, 200, "")
	current := decode[gen.ProfileEntity](t, w)
	current.Effective["upgrade_score_increment"] = 3
	doc, _ := json.Marshal(map[string]any{"doc": current.Effective})
	h.expect(h.sendIfMatch("PUT", fmt.Sprintf("/api/v1/profile-entities/%d", profile), fmt.Sprintf(`"%d"`, current.Revision), string(doc), owner), 200, "")

	const increment = "UPDATE quality_profiles SET upgrade_score_increment = %d WHERE name = '1080p';"
	changed := repo.Commit("v2", files(fmt.Sprintf(increment, 5)))
	pull(changed)
	conflicts := profileNotifications(t, h, contract.ProfileConflictPending)
	if len(conflicts) != 1 || *conflicts[0].Conflicts != 1 || *conflicts[0].EntityName != "1080p" || *conflicts[0].Commit != changed {
		t.Fatalf("conflicts = %+v", conflicts)
	}
	// The same patch pending against a newer value is not a new conflict.
	pull(repo.Commit("v2", files(fmt.Sprintf(increment, 7))))
	if n := len(profileNotifications(t, h, contract.ProfileConflictPending)); n != 1 {
		t.Fatalf("conflict notifications = %d", n)
	}

	// Blocked again after an applied pull is a new spell.
	pull(repo.Commit("v2", files("UPDATE nope SET x = 2;")))
	if n := len(profileNotifications(t, h, contract.ProfileUpdateBlocked)); n != 2 {
		t.Fatalf("blocked notifications = %d", n)
	}

	families, err := metrics.Default.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var exposition bytes.Buffer
	if err := metrics.WriteText(&exposition, families, nil); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"applied", "blocked", "failed"} {
		if want := `bonnyread_profiles_pull_total{db="syn",status="` + status + `"}`; !strings.Contains(exposition.String(), want) {
			t.Errorf("metrics lack %s", want)
		}
	}

	// Profile readers receive the events; viewers do not.
	for role, want := range map[user.Role]bool{user.RoleManager: true, user.RoleViewer: false} {
		u := h.addUser(string(role), role)
		for _, kind := range []string{contract.ProfileUpdateBlocked, contract.ProfilePublishFailed, contract.ProfileConflictPending} {
			eventType, ok := contract.Lookup(kind)
			if !ok {
				t.Fatalf("%s is not in the catalog", kind)
			}
			got, err := h.core.notificationAudience().CanReceive(ctx, h.core.store.Catalog, u.ID, eventType,
				contract.Source{Subject: contract.Subject{Kind: profiles.ProfileDatabaseTarget, ID: fmt.Sprint(db)}})
			if err != nil || got != want {
				t.Fatalf("%s audience of %s = %v, %v", role, kind, got, err)
			}
		}
	}
}
