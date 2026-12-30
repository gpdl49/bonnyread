package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/roleassignment"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

func TestStagedRequestCreationAndFulfilment(t *testing.T) {
	checkPlatformEngines(t, testStagedRequestCreation)
}

func testStagedRequestCreation(t *testing.T, config store.DatabaseConfig) {
	ctx := t.Context()
	f := newTVImportFixture(t, config)
	app, c := f.app, f.app.store.Catalog
	doc, err := gen.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	conforms := func(schema string, body any) {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatal(err)
		}
		if err := doc.Components.Schemas[schema].Value.VisitJSON(value); err != nil {
			t.Fatalf("%s %s: %v", schema, raw, err)
		}
	}
	for _, id := range []string{"alice", "bob", "carol", "dave", "mod"} {
		c.User.Create().SetID(id).SetKind("human").SetUsername(id).SetUsernameFolded(id).SetRole("member").SaveX(ctx)
	}
	as := func(id string, role roleassignment.Role, groups ...string) access.Principal {
		assignments, grants := access.ScopedAssignments(&ent.User{ID: id}, []*ent.RoleAssignment{{Role: role, LibraryGroups: groups}})
		return access.Principal{UserID: id, Assignments: assignments, Grants: grants, CredentialKind: access.CredentialSession, CredentialID: "test"}
	}
	alice, bob, mod := as("alice", "requester"), as("bob", "requester"), as("mod", "manager")

	ingest := func(tvdb int64, seasons int) (int64, []int64) {
		t.Helper()
		input := model.TVCatalogSeries{TVDBID: tvdb, Title: fmt.Sprintf("Series %d", tvdb)}
		for n := range seasons {
			id := tvdb*1000 + int64(n)*10
			input.Seasons = append(input.Seasons, model.TVCatalogSeason{TVDBID: id, Number: n, Episodes: []model.TVCatalogEpisode{{TVDBID: id + 1, Number: 1}, {TVDBID: id + 2, Number: 2}}})
		}
		series, _, err := tvcatalog.IngestTVSeries(ctx, app.store, input)
		if err != nil {
			t.Fatal(err)
		}
		return series.ID, c.Entity.Query().Where(entity.ParentIDEQ(series.ID)).Order(entity.ByNumber()).IDsX(ctx)
	}
	series, seasons := ingest(510, 3)
	str := func(id int64) string { return strconv.FormatInt(id, 10) }
	target := func(raw string) (out gen.RequestTarget) {
		t.Helper()
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	no, yes, all := false, true, gen.RequestPresetAll
	request := func(entityID int64, children ...int64) gen.CreateUserRequest {
		ids := make([]string, len(children))
		for i, id := range children {
			ids[i] = strconv.Quote(str(id))
		}
		return gen.CreateUserRequest{SlotId: tv.MonitoringSlotID, Preset: &all, SearchOnFulfil: &no,
			Target: target(fmt.Sprintf(`{"entityId":"%d","childEntityIds":[%s]}`, entityID, strings.Join(ids, ",")))}
	}
	create := func(p access.Principal, key string, body gen.CreateUserRequest) (RequestResult, error) {
		return app.CreateUserRequest(httpapi.WithPrincipal(ctx, p), gen.CreateUserRequestParams{IdempotencyKey: key}, body)
	}
	fails := func(err error, code string) httpapi.ExtendedProblem {
		t.Helper()
		if got := requestProblemCode(t, err); got != code {
			t.Fatalf("error = %q (%v), want %q", got, err, code)
		}
		var detailed httpapi.ExtendedProblem
		errors.As(err, &detailed)
		return detailed
	}
	ok := func(res RequestResult, err error) gen.UserRequest {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		conforms("UserRequest", res.Body)
		return *res.Body
	}
	row := func(id string) *ent.Intent {
		t.Helper()
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return c.Intent.GetX(ctx, n)
	}
	audits := func(op string) []*ent.AuditEvent {
		return c.AuditEvent.Query().Where(auditevent.OperationIDEQ(op), auditevent.OutcomeEQ(auditevent.OutcomeOk)).Order(auditevent.ByAt(), auditevent.ByID()).AllX(ctx)
	}

	// Every refusal leaves no request, receipt or audit entry behind.
	with := func(body gen.CreateUserRequest, change func(*gen.CreateUserRequest)) gen.CreateUserRequest {
		change(&body)
		return body
	}
	movie := c.Item.Create().SetKind("movie").SetCleanTitle("m").SetTitle("M").SetSortKey(1).SaveX(ctx)
	stub, stubSeasons := ingest(520, 2)
	c.Entity.UpdateOneID(stub).SetCatalogState("stub").SaveX(ctx)
	// The movie needs a slot of its own kind, or it is reported as absent.
	c.SlotDefinition.Update().Where(slotdefinition.MediaKindEQ(slotdefinition.MediaKindMovie)).SetDefaultForRequests(false).ExecX(ctx)
	c.SlotDefinition.Create().SetID("films").SetName("Films").SetMediaKind("movie").SetQualityFamily("video").SetScoreDomain("movie").SetDiscriminator("films").SetDefaultForRequests(true).SaveX(ctx)
	first := request(series, seasons[1])
	for _, tc := range []struct {
		name string
		p    access.Principal
		body gen.CreateUserRequest
		code string
	}{
		{"signed out", access.Principal{}, first, "unauthenticated"},
		{"viewer", as("carol", "viewer"), first, "forbidden"},
		{"unplaced series outside library", as("alice", "requester", "other"), first, "not_found"},
		{"placed series outside library", as("alice", "requester", "other"), request(f.info.SeasonID), "not_found"},
		{"bypass without approval right", alice, with(first, func(b *gen.CreateUserRequest) { b.BypassQuota = &yes }), "forbidden"},
		{"unknown slot", alice, with(first, func(b *gen.CreateUserRequest) { b.SlotId = "missing" }), "not_found"},
		{"slot of another kind", alice, with(first, func(b *gen.CreateUserRequest) { b.SlotId = "films" }), "not_found"},
		{"unknown entity", alice, request(999999), "not_found"},
		{"two targets", alice, with(first, func(b *gen.CreateUserRequest) { b.Target = target(`{"entityId":"1","itemId":"1"}`) }), "validation_failed"},
		{"malformed ID", alice, with(first, func(b *gen.CreateUserRequest) { b.Target = target(`{"entityId":"01"}`) }), "validation_failed"},
		{"movie", alice, with(first, func(b *gen.CreateUserRequest) {
			b.SlotId, b.Target = "films", target(fmt.Sprintf(`{"itemId":"%d"}`, movie.ID))
		}), "validation_failed"},
		{"single episode", alice, with(first, func(b *gen.CreateUserRequest) { b.Target = target(fmt.Sprintf(`{"itemId":"%d"}`, f.info.ID)) }), "validation_failed"},
		{"no preset", alice, with(first, func(b *gen.CreateUserRequest) { b.Preset = nil }), "validation_failed"},
		{"no search choice", alice, with(first, func(b *gen.CreateUserRequest) { b.SearchOnFulfil = nil }), "validation_failed"},
		{"season of another series", alice, request(series, f.info.SeasonID), "validation_failed"},
		{"specials without opt-in", alice, request(series, seasons[0]), "validation_failed"},
		{"stub series", alice, request(stubSeasons[1]), "conflict"},
		{"no key", alice, first, "validation_failed"},
	} {
		key := "refused"
		if tc.name == "no key" {
			key = ""
		}
		if res, err := create(tc.p, key, tc.body); requestProblemCode(t, err) != tc.code || res.Body != nil {
			t.Fatalf("%s: %+v %v, want %s", tc.name, res, err, tc.code)
		}
	}
	if c.Intent.Query().Where(intent.OriginEQ(intent.OriginUserRequest)).CountX(ctx) != 0 || c.Operation.Query().CountX(ctx) != 0 || len(audits("createUserRequest")) != 0 {
		t.Fatal("refused creation left rows")
	}
	broken := alice
	broken.CredentialKind = "invalid"
	if _, err := create(broken, "one", first); err == nil {
		t.Fatal("expected a failed audit")
	}

	// Concurrent copies of one submission create one request.
	var wg sync.WaitGroup
	results, errs := make([]RequestResult, 4), make([]error, 4)
	for i := range results {
		wg.Go(func() { results[i], errs[i] = create(alice, "one", first) })
	}
	wg.Wait()
	fresh := 0
	for i, res := range results {
		if ok(res, errs[i]).Id != results[0].Body.Id || res.ETag != results[0].ETag {
			t.Fatalf("submission copies differ: %+v", results)
		}
		if !res.Replayed {
			fresh++
		}
	}
	a := *results[0].Body
	if fresh != 1 || c.Intent.Query().Where(intent.OriginEQ(intent.OriginUserRequest)).CountX(ctx) != 1 || len(audits("createUserRequest")) != 1 {
		t.Fatalf("%d fresh submissions", fresh)
	}
	if a.Status != gen.UserRequestStatusPending || a.QuotaUnits != 1 || a.RequestedBy != "alice" || *a.Preset != all || *a.SearchOnFulfil || *a.IgnoreQuota {
		t.Fatalf("created: %+v", a)
	}
	_, err = create(alice, "one", request(series, seasons[2]))
	fails(err, "idempotency_key_reused")
	_, err = create(as("alice", "viewer"), "one", first)
	fails(err, "forbidden")

	// Overlap names only requests the credential can read now, and a bypass
	// does not lift it. The same season is free for another requester.
	overlap := fails(errorOf(create(alice, "two", request(series))), "request_overlap")
	if len(overlap.ProblemBody("req").(gen.RequestOverlapProblem).RequestIds) != 1 || overlap.ProblemBody("req").(gen.RequestOverlapProblem).RequestIds[0] != a.Id {
		t.Fatalf("overlap: %+v", overlap)
	}
	conforms("RequestOverlap", overlap.ProblemBody("req"))
	capped := alice
	capped.Cap = []string{"request:create"}
	overlap = fails(errorOf(create(capped, "two", first)), "request_overlap")
	if len(overlap.ProblemBody("req").(gen.RequestOverlapProblem).RequestIds) != 0 {
		t.Fatal("overlap disclosed an unreadable request")
	}
	conforms("RequestOverlap", overlap.ProblemBody("req"))
	// A role that may bypass is also auto-approved for the slot.
	_, modSeasons := ingest(540, 2)
	modFirst := with(request(modSeasons[1]), func(b *gen.CreateUserRequest) { b.BypassQuota = &yes })
	m := ok(create(mod, "mod-1", modFirst))
	if m.Status != gen.UserRequestStatusApproved || !*m.IgnoreQuota || audits("createUserRequest")[1].Diff["bypassQuota"] != true {
		t.Fatalf("bypassed creation: %+v", m)
	}
	fails(errorOf(create(mod, "mod-2", modFirst)), "request_overlap")

	// Quota: a request larger than the whole limit has no reset time.
	c.RequestQuota.Create().SetMediaKind("tv").SetUserID("bob").SetDays(7).SetUnitLimit(10).ExecX(ctx)
	long, longSeasons := ingest(530, 12)
	quota := fails(errorOf(create(bob, "long", request(long))), "quota_exceeded")
	if body := quota.ProblemBody("req").(gen.QuotaExceededProblem); !body.ResetsAt.IsNull() || body.Used != 0 || body.Limit != 10 || body.Remaining != 10 {
		t.Fatalf("empty window: %+v", body)
	}
	conforms("QuotaExceeded", quota.ProblemBody("req"))
	b := ok(create(bob, "ten", request(long, longSeasons[1:11]...)))
	if b.QuotaUnits != 10 {
		t.Fatalf("units: %+v", b)
	}
	quota = fails(errorOf(create(bob, "one-more", request(series, seasons[1]))), "quota_exceeded")
	if body := quota.ProblemBody("req").(gen.QuotaExceededProblem); body.ResetsAt.IsNull() || body.Used != 10 || body.Remaining != 0 {
		t.Fatalf("full window: %+v", body)
	}
	conforms("QuotaExceeded", quota.ProblemBody("req"))

	approve := func(p access.Principal, id, key string, body *gen.ApproveRequest) (RequestResult, error) {
		return app.ApproveUserRequest(httpapi.WithPrincipal(ctx, p), id, gen.ApproveUserRequestParams{IdempotencyKey: key, IfMatch: requestapi.RequestTag(row(id), nil)}, body)
	}
	changes := func() int { return c.Event.Query().Where(event.TypeEQ("item_slot.monitoring_changed")).CountX(ctx) }
	before, slots, follows := changes(), c.ItemSlot.Query().CountX(ctx), c.Follow.Query().CountX(ctx)
	unfulfilled := func(id string) {
		t.Helper()
		r := row(id)
		if r.Status != "pending" || r.FulfilledAt != nil || r.IgnoreQuota || changes() != before || c.ItemSlot.Query().CountX(ctx) != slots || len(audits("approveUserRequest")) != 0 {
			t.Fatalf("failed approval left effects: %+v", r)
		}
	}
	bypass := &gen.ApproveRequest{BypassQuota: &yes}
	fails(errorOf(approve(bob, b.Id, "no", bypass)), "forbidden")
	fails(errorOf(approve(as("mod", "manager", "other"), b.Id, "no", bypass)), "not_found")
	other := "films"
	fails(errorOf(approve(mod, b.Id, "no", &gen.ApproveRequest{SlotId: &other})), "conflict")
	// Rows without stored choices fail closed.
	old := c.Intent.Create().SetOrigin(intent.OriginUserRequest).SetRequestedBy("dave").SetEntityID(seasons[2]).SetTargetKey(model.EntityTargetKey(seasons[2])).SetSlotDefinitionID(tv.MonitoringSlotID).SetIncludeSpecials(false).SetQuotaUnits(1).SetStatus("pending").SaveX(ctx)
	fails(errorOf(approve(mod, str(old.ID), "no", nil)), "conflict")
	unfulfilled(str(old.ID))
	// A conflicting Follow on the last season rolls back the earlier ones.
	conflict := c.Follow.Create().SetEntityID(longSeasons[10]).SetSlotDefinitionID(tv.MonitoringSlotID).SetAdmission("all").SetMonitor("none").SetSearchOnAdd(false).SaveX(ctx)
	fails(errorOf(approve(mod, b.Id, "no", bypass)), "conflict")
	unfulfilled(b.Id)
	c.Follow.DeleteOne(conflict).ExecX(ctx)
	brokenMod := mod
	brokenMod.CredentialKind = "invalid"
	if _, err := approve(brokenMod, b.Id, "no", bypass); err == nil {
		t.Fatal("expected a failed audit")
	}
	unfulfilled(b.Id)

	done, err := approve(mod, b.Id, "b", bypass)
	if got := ok(done, err); got.Status != gen.UserRequestStatusApproved || got.FulfilledAt == nil || !*got.IgnoreQuota || got.RequestedBy != "bob" {
		t.Fatalf("approved: %+v", got)
	}
	if got := audits("approveUserRequest"); len(got) != 1 || got[0].Diff["bypassQuota"] != true || got[0].ActorUserID != "mod" {
		t.Fatalf("approval audit: %+v", got)
	}
	if changes() != before+20 || c.Follow.Query().CountX(ctx) != follows+10 {
		t.Fatalf("monitoring changes = %d", changes()-before)
	}
	// The bypassed units no longer count, so the refused request now fits.
	b2 := ok(create(bob, "one-more", request(series, seasons[1])))

	// Requests that overlap across requesters monitor each episode once.
	ok(approve(mod, a.Id, "a", nil))
	if changes() != before+22 {
		t.Fatalf("season monitoring changes = %d", changes()-before)
	}
	ok(approve(mod, b2.Id, "b2", nil))
	whole := ok(create(as("carol", "member"), "whole", request(series)))
	if whole.Status != gen.UserRequestStatusApproved || whole.QuotaUnits != 2 {
		t.Fatalf("whole series: %+v", whole)
	}
	if changes() != before+24 || c.ItemSlot.Query().CountX(ctx) != slots+24 {
		t.Fatalf("overlapping approvals repeated monitoring: %d changes", changes()-before)
	}
	replay, err := approve(mod, b.Id, "b", bypass)
	if ok(replay, err); !replay.Replayed || replay.ETag != done.ETag || changes() != before+24 {
		t.Fatalf("replay: %+v", replay)
	}
	if c.TVSearch.Query().CountX(ctx) != 0 || c.Download.Query().CountX(ctx) != 0 {
		t.Fatal("approval started acquisition")
	}

	// Once placed, the series is in its root's library group. A requester
	// limited to that group can request it; another group's cannot see it.
	c.LibraryGroup.Create().SetID("tv").SetName("TV").SetNameFolded("tv").SaveX(ctx)
	c.LibraryGroupMember.Create().SetRootFolderID(tv.MonitoringRootID).SetLibraryGroupID("tv").SaveX(ctx)
	g := ok(create(as("carol", "requester", "tv"), "grouped", request(long, longSeasons[1])))
	fails(errorOf(create(as("bob", "requester", "other"), "grouped", request(long, longSeasons[11]))), "not_found")
	// A replay is authorized against the current library, not the original one.
	fails(errorOf(create(as("carol", "requester", "other"), "grouped", request(long, longSeasons[1]))), "not_found")
	fails(errorOf(approve(as("mod", "manager", "other"), g.Id, "g", nil)), "not_found")
	ok(approve(as("mod", "manager", "tv"), g.Id, "g", nil))
	if changes() != before+24 || c.Intent.Query().Where(intent.OriginEQ(intent.OriginUserRequest)).Where(intent.StatusEQ("approved"), intent.FulfilledAtIsNil()).CountX(ctx) != 0 {
		t.Fatal("scoped approval repeated monitoring or lacks its fulfilment time")
	}
}

func errorOf(_ RequestResult, err error) error { return err }
