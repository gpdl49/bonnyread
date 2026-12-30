package app

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/pcdtest"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpatch"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
)

const publishToken = "synthetic-push-token-not-a-secret"

func (h *identityHarness) sendIfMatch(method, route, ifMatch, body string, cred credential) *httptest.ResponseRecorder {
	h.t.Helper()
	r := h.request(method, route, body, cred)
	r.Header.Set("If-Match", ifMatch)
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, r)
	return w
}

func entityIDByName(t *testing.T, h *identityHarness, db int64, name string) int64 {
	t.Helper()
	return h.core.store.Catalog.PcdEntity.Query().Where(pcdentity.DatabaseID(db), pcdentity.Name(name)).OnlyIDX(t.Context())
}

func publishEvents(t *testing.T, h *identityHarness, db int64) map[pcdevent.Type][]map[string]any {
	t.Helper()
	out := map[pcdevent.Type][]map[string]any{}
	for _, e := range h.core.store.Catalog.PcdEvent.Query().Where(pcdevent.DatabaseID(db)).AllX(t.Context()) {
		out[e.Type] = append(out[e.Type], e.Detail)
	}
	return out
}

// TestProfileDatabasePublish authors drafts over HTTP and publishes them
// to a served repository (PRF-056..062, D28): a clean publish lands and
// satisfies the drafts, a lost response reconciles, and an ambiguous
// failure is unknown and keeps the drafts.
func TestProfileDatabasePublish(t *testing.T) {
	schema := pcdtest.Schema(t)
	repo := pcdtest.NewRepo(t)
	repo.Commit("main", map[string]string{"pcd.json": pcdtest.Manifest(schema, "1.1.0"), "ops/0.base.sql": pcdAppOps})
	srv := pcdtest.Serve(t, repo, publishToken, false)

	h := openIdentityApp(t, nil)
	owner := cookieCredential(h.login())
	ctx := t.Context()
	w := h.send("POST", "/api/v1/profile-databases", fmt.Sprintf(`{"name":"Synthetic","shortName":"syn","repoUrl":%q,"accessToken":%q}`, srv.URL, publishToken), owner)
	h.expect(w, 201, "")
	db := decode[gen.ProfileDatabase](t, w).Id
	if _, err := h.core.profileService().PullProfileDatabase(ctx, db, pcdpull.TriggerLink, ""); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/profile-databases/" + fmt.Sprint(db)

	// Drafts need a writable database.
	draftCF := `{"kind":"custom_format","layer":"draft","doc":{"name":"AV1","include_in_rename":true}}`
	h.expect(h.send("POST", base+"/entities", draftCF, owner), 409, "profile_entity_unsupported")
	h.expect(h.send("POST", base+"/publish", `{"message":"x"}`, owner), 409, "profile_database_unsupported")
	h.expect(h.send("PATCH", base, `{"writable":true}`, owner), 200, "")
	h.expect(h.send("POST", base+"/publish", `{"message":"x"}`, owner), 409, "no_drafts")

	w = h.send("POST", base+"/entities", draftCF, owner)
	h.expect(w, 201, "")
	av1 := decode[gen.ProfileEntityWrite](t, w).Entity
	if av1.Origin != "local" || av1.Patches[0].Path != "create" || av1.Patches[0].Layer != "draft" {
		t.Fatalf("draft entity = %+v", av1)
	}
	// A draft edit of the upstream profile scores the new format.
	profile := entityIDByName(t, h, db, "1080p")
	w = h.send("GET", fmt.Sprintf("/api/v1/profile-entities/%d", profile), "", owner)
	h.expect(w, 200, "")
	current := decode[gen.ProfileEntity](t, w)
	current.Effective[fmt.Sprintf("scores[%d][*]", av1.Id)] = 50
	doc, _ := json.Marshal(map[string]any{"doc": current.Effective})
	h.expect(h.sendIfMatch("PUT", fmt.Sprintf("/api/v1/profile-entities/%d?layer=draft", profile), fmt.Sprintf(`"%d"`, current.Revision), string(doc), owner), 200, "")

	w = h.send("GET", base+"/drafts", "", owner)
	h.expect(w, 200, "")
	if drafts := decode[gen.ProfileDraftList](t, w); len(drafts.Items) != 2 {
		t.Fatalf("drafts = %+v", drafts)
	}
	// Selecting only the score adds the format's create (PRF-056).
	scoreDraft := h.core.store.Catalog.PcdPatch.Query().Where(pcdpatch.EntityID(profile), pcdpatch.LayerEQ(pcdpatch.LayerDraft)).OnlyIDX(ctx)
	plan, err := h.core.pcdRepository().PlanPcdPublish(ctx, db, []int64{scoreDraft})
	if err != nil || len(plan.PatchIDs) != 2 || len(plan.Changes) != 2 {
		t.Fatalf("closure = %+v, %v", plan, err)
	}

	h.expect(h.send("POST", base+"/publish", fmt.Sprintf(`{"message":"Add AV1","patchIds":[%d]}`, scoreDraft), owner), 202, "")
	out, err := h.core.profileService().PublishProfileDatabase(ctx, profiles.PublishArgs{DatabaseID: db, PatchIDs: []int64{scoreDraft}, Message: "Add AV1"})
	if err != nil || out.Outcome != pcd.PushPublished || out.Path != "ops/1.add-av1.sql" || srv.Tip("main") != out.Commit {
		t.Fatalf("publish = %+v, %v", out, err)
	}
	if op := srv.Show(out.Commit, out.Path); !strings.Contains(op, "INSERT INTO custom_formats") || !strings.Contains(op, "'AV1'") {
		t.Fatalf("op =\n%s", op)
	}
	srv.Fsck()
	row := h.core.store.Catalog.PcdDatabase.GetX(ctx, db)
	if *row.PinnedCommit != out.Commit {
		t.Fatalf("pin = %s, want %s", *row.PinnedCommit, out.Commit)
	}
	if n := h.core.store.Catalog.PcdPatch.Query().Where(pcdpatch.LayerEQ(pcdpatch.LayerDraft)).CountX(ctx); n != 0 {
		t.Fatalf("%d drafts left after publishing", n)
	}
	if e := h.core.store.Catalog.PcdEntity.GetX(ctx, av1.Id); e.Origin != pcdentity.OriginUpstream || !e.UpstreamPresent {
		t.Fatalf("published entity = %+v", e)
	}
	events := publishEvents(t, h, db)
	if len(events[pcdevent.TypePublished]) != 2 || events[pcdevent.TypePublished][0]["commit"] != out.Commit {
		t.Fatalf("published events = %v", events[pcdevent.TypePublished])
	}

	// A lost response reconciles against the remote tip.
	edit := func(include bool) {
		t.Helper()
		w := h.send("GET", fmt.Sprintf("/api/v1/profile-entities/%d", av1.Id), "", owner)
		h.expect(w, 200, "")
		e := decode[gen.ProfileEntity](t, w)
		e.Effective["include_in_rename"] = include
		doc, _ := json.Marshal(map[string]any{"doc": e.Effective})
		h.expect(h.sendIfMatch("PUT", fmt.Sprintf("/api/v1/profile-entities/%d?layer=draft", av1.Id), fmt.Sprintf(`"%d"`, e.Revision), string(doc), owner), 200, "")
	}
	edit(false)
	srv.DropPushResponse.Store(true)
	out, err = h.core.profileService().PublishProfileDatabase(ctx, profiles.PublishArgs{DatabaseID: db, Message: "Rename off"})
	srv.DropPushResponse.Store(false)
	if err != nil || out.Outcome != pcd.PushReconciled || srv.Tip("main") != out.Commit {
		t.Fatalf("lost response publish = %+v, %v", out, err)
	}

	// A server error is unknown: nothing is replayed and the draft stays.
	edit(true)
	tip := srv.Tip("main")
	srv.FailPushNoWrite.Store(true)
	out, err = h.core.profileService().PublishProfileDatabase(ctx, profiles.PublishArgs{DatabaseID: db, Message: "Rename on"})
	srv.FailPushNoWrite.Store(false)
	if err != nil || out.Outcome != pcd.PushUnknown || srv.Tip("main") != tip {
		t.Fatalf("unknown publish = %+v, %v", out, err)
	}
	if n := h.core.store.Catalog.PcdPatch.Query().Where(pcdpatch.LayerEQ(pcdpatch.LayerDraft)).CountX(ctx); n != 1 {
		t.Fatalf("drafts after an unknown publish = %d", n)
	}
	failed := publishEvents(t, h, db)[pcdevent.TypePublishFailed]
	if len(failed) != 1 || failed[0]["outcome"] != "unknown" || failed[0]["stage"] != "push" {
		t.Fatalf("publish_failed events = %v", failed)
	}
	notified := profileNotifications(t, h, contract.ProfilePublishFailed)
	if len(notified) != 1 || *notified[0].Outcome != "unknown" || *notified[0].Stage != "push" {
		t.Fatalf("publish_failed notifications = %+v", notified)
	}
	// A pending draft refuses the publish.
	h.core.store.Catalog.PcdPatch.Update().Where(pcdpatch.LayerEQ(pcdpatch.LayerDraft)).SetState(pcdpatch.StatePending).ExecX(ctx)
	h.expect(h.send("POST", base+"/publish", `{"message":"x"}`, owner), 409, "drafts_pending")
	for _, entry := range h.audit("profile_database.publish_queued") {
		raw, _ := json.Marshal(entry)
		if strings.Contains(string(raw), publishToken) {
			t.Fatal("an audit entry contains the token")
		}
	}
}

// TestProfileDatabasePublishLocal publishes the Local database to an empty
// repository and converts it to a git database (PRF-063).
func TestProfileDatabasePublishLocal(t *testing.T) {
	schema := pcdtest.Schema(t)
	previous := pcdSchemaURL
	pcdSchemaURL = schema.URL()
	t.Cleanup(func() { pcdSchemaURL = previous })
	srv := pcdtest.Serve(t, nil, publishToken, false)

	h := openIdentityApp(t, nil)
	owner := cookieCredential(h.login())
	ctx := t.Context()
	local := h.core.store.Catalog.PcdDatabase.Create().SetName("Local").SetShortName("local").SetKind(pcddatabase.KindLocal).SetWritable(true).SaveX(ctx).ID
	base := "/api/v1/profile-databases/" + fmt.Sprint(local)

	w := h.send("POST", base+"/entities", `{"kind":"custom_format","doc":{"name":"Mine","include_in_rename":false}}`, owner)
	h.expect(w, 201, "")
	mine := decode[gen.ProfileEntityWrite](t, w).Entity
	if mine.Patches[0].Layer != "draft" {
		t.Fatalf("Local write layer = %s", mine.Patches[0].Layer)
	}
	h.expect(h.send("POST", base+"/publish", `{"message":"x"}`, owner), 409, "profile_database_unsupported")

	body := fmt.Sprintf(`{"name":"Mine","shortName":"mine","repoUrl":%q,"accessToken":%q}`, srv.URL, publishToken)
	w = h.send("POST", base+"/publish-repository", body, owner)
	h.expect(w, 200, "")
	if strings.Contains(w.Body.String(), publishToken) {
		t.Fatal("the response contains the token")
	}
	db := decode[gen.ProfileDatabase](t, w)
	if db.Kind != "git" || db.Name != "Mine" || !db.HasAccessToken || db.PinnedCommit.MustGet() != srv.Tip("main") {
		t.Fatalf("converted = %+v", db)
	}
	if !strings.Contains(srv.Show("main", "pcd.json"), pcd.PublishSchemaSpec) || !strings.Contains(srv.Show("main", "ops/0.initial.sql"), "'Mine'") {
		t.Fatal("initial tree is incomplete")
	}
	if e := h.core.store.Catalog.PcdEntity.GetX(ctx, mine.Id); e.DatabaseID != local || e.Origin != pcdentity.OriginUpstream {
		t.Fatalf("entity after conversion = %+v", e)
	}
	if n := h.core.store.Catalog.PcdDatabase.Query().Where(pcddatabase.KindEQ(pcddatabase.KindLocal)).CountX(ctx); n != 1 {
		t.Fatalf("Local databases after conversion = %d", n)
	}
	// A second first-publish to the same repository is refused.
	h.expect(h.send("POST", base+"/publish-repository", body, owner), 409, "profile_database_unsupported")
	newLocal := h.core.store.Catalog.PcdDatabase.Query().Where(pcddatabase.KindEQ(pcddatabase.KindLocal)).OnlyIDX(ctx)
	h.expect(h.send("POST", fmt.Sprintf("/api/v1/profile-databases/%d/entities", newLocal), `{"kind":"custom_format","doc":{"name":"Other","include_in_rename":false}}`, owner), 201, "")
	h.expect(h.send("POST", fmt.Sprintf("/api/v1/profile-databases/%d/publish-repository", newLocal), strings.Replace(body, `"mine"`, `"other"`, 1), owner), 409, "repository_not_empty")
}
