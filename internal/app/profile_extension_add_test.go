package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/pcdtest"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// TestProfileDatabaseAddExtension adds the extension schema to a served git
// database (PRF-068): refused without the acknowledgement or when nothing
// can be pushed, then one commit that rewrites pcd.json and is pulled.
func TestProfileDatabaseAddExtension(t *testing.T) {
	schema := pcdtest.Schema(t)
	extension := pcdtest.Extension(t)
	// An extension release whose op fails replay must never be pushed.
	broken := pcdtest.NewRepo(t)
	broken.Tag("0.1.0", broken.Commit("main", map[string]string{"pcd.json": `{"name":"bonnyread-pcd"}`, "ops/0.schema.sql": "CREATE TABLE bx_broken (;"}))
	pcd.AllowExtensionRemoteForTests(broken.URL())
	previous := pcdExtensionURL
	pcdExtensionURL = extension.URL()
	t.Cleanup(func() { pcdExtensionURL = previous })

	repo := pcdtest.NewRepo(t)
	repo.Commit("main", map[string]string{"pcd.json": pcdtest.Manifest(schema, "1.1.0"), "ops/0.base.sql": pcdAppOps})
	srv := pcdtest.Serve(t, repo, publishToken, false)

	h := openIdentityApp(t, nil)
	owner := cookieCredential(h.login())
	ctx := t.Context()
	w := h.send("POST", "/api/v1/profile-databases", fmt.Sprintf(`{"name":"Synthetic","shortName":"syn","repoUrl":%q}`, srv.URL), owner)
	h.expect(w, 201, "")
	db := decode[gen.ProfileDatabase](t, w).Id
	if _, err := h.core.profileService().PullProfileDatabase(ctx, db, pcdpull.TriggerLink, ""); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/profile-databases/" + fmt.Sprint(db)
	route := base + "/extension"
	const ack = `{"acknowledge":true}`

	for _, body := range []string{`{}`, `{"acknowledge":false}`} {
		w = h.send("POST", route, body, owner)
		h.expect(w, 422, "acknowledgement_required")
		if !strings.Contains(w.Body.String(), "not Profilarr-compatible") {
			t.Fatalf("warning = %s", w.Body.String())
		}
	}
	h.expect(h.send("POST", route, ack, owner), 409, "profile_database_unsupported")
	h.expect(h.send("PATCH", base, `{"writable":true}`, owner), 200, "")
	h.expect(h.send("POST", route, ack, owner), 422, "token_required")
	h.expect(h.send("PATCH", base, fmt.Sprintf(`{"accessToken":%q}`, publishToken), owner), 200, "")
	h.expect(h.send("POST", route, `{"acknowledge":true,"version":"^1.0.0"}`, owner), 422, "invalid_extension_version")

	h.addUser("plain", user.RoleMember)
	h.expect(h.send("POST", route, ack, cookieCredential(h.loginAs("plain"))), 403, "forbidden")

	local := h.core.store.Catalog.PcdDatabase.Create().SetName("Mine").SetShortName("mine").SetKind(pcddatabase.KindLocal).SetWritable(true).SaveX(ctx).ID
	h.expect(h.send("POST", fmt.Sprintf("/api/v1/profile-databases/%d/extension", local), ack, owner), 409, "profile_database_unsupported")

	// An unresolvable version is refused by the request and by the job.
	tip := srv.Tip("main")
	h.expect(h.send("POST", route, `{"acknowledge":true,"version":"^0.2.0"}`, owner), 422, "extension_unavailable")
	failed := func(version, stage string) {
		t.Helper()
		out, err := h.core.profileService().AddProfileExtension(ctx, profiles.ExtensionArgs{DatabaseID: db, Version: version})
		if err != nil || out.Outcome != pcd.PushFailed || srv.Tip("main") != tip {
			t.Fatalf("add %s = %+v, %v", version, out, err)
		}
		events := publishEvents(t, h, db)[pcdevent.TypePublishFailed]
		if last := events[len(events)-1]; last["stage"] != stage || last["change"] != "extension_added" {
			t.Fatalf("publish_failed = %v", events)
		}
	}
	failed("^0.2.0", "verify")
	pcdExtensionURL = broken.URL()
	failed("^0.1.0", "verify")
	pcdExtensionURL = extension.URL()

	w = h.send("POST", route, ack, owner)
	h.expect(w, 202, "")
	if body := decode[gen.ProfileDatabase](t, w); !body.ProfilarrCompatible {
		t.Fatalf("queued = %+v", body)
	}
	queued := h.audit("profile_database.extension_queued")
	if len(queued) != 1 {
		t.Fatalf("queued audit = %v", queued)
	}
	out, err := h.core.profileService().AddProfileExtension(ctx, profiles.ExtensionArgs{DatabaseID: db, Version: "^0.1.0", ActorID: queued[0].ActorUserID})
	if err != nil || out.Outcome != pcd.PushPublished || srv.Tip("main") != out.Commit || out.Commit == tip {
		t.Fatalf("add = %+v, %v", out, err)
	}
	srv.Fsck()
	manifest, err := pcd.ParseManifest([]byte(srv.Show(out.Commit, "pcd.json")))
	if err != nil || len(manifest.Dependencies) != 2 || manifest.Dependencies[extension.URL()] != "^0.1.0" || manifest.Name != "Synthetic" {
		t.Fatalf("pcd.json = %+v, %v", manifest, err)
	}
	if srv.Show(out.Commit, "ops/0.base.sql") != srv.Show(tip, "ops/0.base.sql") {
		t.Fatal("the ops changed")
	}

	w = h.send("GET", base, "", owner)
	h.expect(w, 200, "")
	got := decode[gen.ProfileDatabase](t, w)
	if v, err := got.ExtensionVersion.Get(); err != nil || v != "0.1.0" || got.ProfilarrCompatible {
		t.Fatalf("database = %s", w.Body.String())
	}
	added := h.audit("profile_database.extension_added")
	if len(added) != 1 || added[0].ActorUserID != queued[0].ActorUserID {
		t.Fatalf("audit = %v", added)
	}
	raw, _ := json.Marshal(added[0])
	if !strings.Contains(string(raw), out.Commit) || !strings.Contains(string(raw), "^0.1.0") || strings.Contains(string(raw), publishToken) {
		t.Fatalf("audit = %s", raw)
	}
	if events := publishEvents(t, h, db)[pcdevent.TypePublished]; len(events) != 1 || events[0]["commit"] != out.Commit {
		t.Fatalf("published = %v", events)
	}
	h.expect(h.send("POST", route, ack, owner), 409, "extension_already_declared")
}
