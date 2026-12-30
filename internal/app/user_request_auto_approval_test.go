package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/roleassignment"
)

func TestStagedRequestAutoApproval(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		f := newTVImportFixture(t, config)
		app, c := f.app, f.app.store.Catalog
		c.User.Create().SetID("alice").SetKind("human").SetUsername("alice").SetUsernameFolded("alice").SetRole("member").SaveX(ctx)
		grant := func(role roleassignment.Role, groups ...string) *ent.RoleAssignment {
			return &ent.RoleAssignment{Role: role, LibraryGroups: groups}
		}
		as := func(rows ...*ent.RoleAssignment) access.Principal {
			p := draftRequestPrincipal(rows...)
			p.CredentialKind, p.CredentialID = access.CredentialSession, "test"
			return p
		}
		member := as(grant("member"))
		var tvdb int64 = 700
		// Each scenario gets its own series with specials, S1 and S2, two episodes each.
		ingest := func() []int64 {
			t.Helper()
			tvdb++
			input := model.TVCatalogSeries{TVDBID: tvdb, Title: fmt.Sprintf("Series %d", tvdb)}
			for n := range 3 {
				id := tvdb*1000 + int64(n)*10
				input.Seasons = append(input.Seasons, model.TVCatalogSeason{TVDBID: id, Number: n, Episodes: []model.TVCatalogEpisode{{TVDBID: id + 1, Number: 1}, {TVDBID: id + 2, Number: 2}}})
			}
			series, _, err := tvcatalog.IngestTVSeries(ctx, app.store, input)
			if err != nil {
				t.Fatal(err)
			}
			return append([]int64{series.ID}, c.Entity.Query().Where(entity.ParentIDEQ(series.ID)).Order(entity.ByNumber()).IDsX(ctx)...)
		}
		create := func(p access.Principal, key string, target int64) (RequestResult, error) {
			t.Helper()
			no, all := false, gen.RequestPresetAll
			body := gen.CreateUserRequest{SlotId: tv.MonitoringSlotID, Preset: &all, SearchOnFulfil: &no}
			if err := body.Target.FromRequestEntityTarget(gen.RequestEntityTarget{EntityId: strconv.FormatInt(target, 10)}); err != nil {
				t.Fatal(err)
			}
			return app.CreateUserRequest(httpapi.WithPrincipal(ctx, p), gen.CreateUserRequestParams{IdempotencyKey: key}, body)
		}
		status := func(p access.Principal, key string, target int64, want gen.UserRequestStatus) RequestResult {
			t.Helper()
			res, err := create(p, key, target)
			if err != nil || res.Body.Status != want || (res.Body.FulfilledAt != nil) != (want == gen.UserRequestStatusApproved) {
				t.Fatalf("%s: %+v %v, want %s", key, res.Body, err, want)
			}
			return res
		}
		// Everything that a creation can write.
		state := func() [8]int {
			return [8]int{c.Intent.Query().Where(intent.OriginEQ(intent.OriginUserRequest)).CountX(ctx), c.Operation.Query().CountX(ctx), c.Title.Query().CountX(ctx), c.TitleSlot.Query().CountX(ctx),
				c.ItemSlot.Query().CountX(ctx), c.Follow.Query().CountX(ctx), c.Event.Query().Where(event.TypeEQ("item_slot.monitoring_changed")).CountX(ctx),
				c.AuditEvent.Query().Where(auditevent.OutcomeEQ("ok")).CountX(ctx)}
		}
		refused := func(p access.Principal, key string, target int64, code string) {
			t.Helper()
			before := state()
			if _, err := create(p, key, target); requestProblemCode(t, err) != code {
				t.Fatalf("%s: %v, want %s", key, err, code)
			}
			if after := state(); after != before {
				t.Fatalf("%s left effects: %v, was %v", key, after, before)
			}
		}

		// An upgraded installation has no default slot until its first start.
		one := ingest()
		c.SlotDefinition.UpdateOneID(tv.MonitoringSlotID).SetDefaultForRequests(false).ExecX(ctx)
		refused(member, "one", one[2], "slot_not_requestable")
		if err := app.tvMonitoringRoot().EnsureRequestSlot(ctx); err != nil {
			t.Fatal(err)
		}

		// With the root unavailable, the request is approved and waits for its job.
		if err := os.Rename(f.library, f.library+"-offline"); err != nil {
			t.Fatal(err)
		}
		idle := state()
		waiting, err := create(member, "offline", ingest()[2])
		if err != nil || waiting.Body.Status != gen.UserRequestStatusApproved || waiting.Body.FulfilledAt != nil || *waiting.Body.DecidedBy != "alice" {
			t.Fatalf("deferred auto-approval: %+v %v", waiting.Body, err)
		}
		if got := state(); got != [8]int{idle[0] + 1, idle[1] + 1, idle[2], idle[3], idle[4], idle[5], idle[6], idle[7] + 1} {
			t.Fatalf("deferred effects %v, was %v", got, idle)
		}
		if deferred := c.AuditEvent.Query().Where(auditevent.OperationIDEQ("createUserRequest"), auditevent.OutcomeEQ("ok")).OnlyX(ctx); deferred.Diff["autoApproved"] != true || deferred.Diff["fulfilled"] != false {
			t.Fatalf("deferred audit: %+v", deferred.Diff)
		}
		jobs, err := app.store.Queue.JobList(ctx, river.NewJobListParams().Kinds(requestpolicy.FulfilArgs{}.Kind()))
		if err != nil || len(jobs.Jobs) != 1 || strconv.FormatInt(jobRequest(t, jobs.Jobs[0]), 10) != waiting.Body.Id {
			t.Fatalf("deferred jobs: %+v %v", jobs, err)
		}
		if err := os.Rename(f.library+"-offline", f.library); err != nil {
			t.Fatal(err)
		}
		before := state()
		first := status(member, "one", one[2], gen.UserRequestStatusApproved)
		want := before
		for i, added := range [8]int{1, 1, 1, 1, 2, 1, 2, 1} {
			want[i] += added
		}
		if got := state(); got != want {
			t.Fatalf("effects %v, want %v", got, want)
		}
		if *first.Body.DecidedBy != "alice" || first.Body.RequestedBy != "alice" || first.Body.QuotaUnits != 1 || *first.Body.IgnoreQuota {
			t.Fatalf("approved request: %+v", first.Body)
		}
		entry := c.AuditEvent.Query().Where(auditevent.OperationIDEQ("createUserRequest"), auditevent.OutcomeEQ("ok"), auditevent.TargetIDEQ(first.Body.Id)).OnlyX(ctx)
		if entry.Diff["autoApproved"] != true || entry.Diff["to"] != "approved" || entry.Diff["fulfilled"] != true || entry.ActorUserID != "alice" {
			t.Fatalf("audit: %+v", entry)
		}
		replay, err := create(member, "one", one[2])
		if err != nil || !replay.Replayed || replay.ETag != first.ETag || state() != want {
			t.Fatalf("replay: %+v %v", replay, err)
		}
		refused(member, "again", one[0], "request_overlap")

		// Withdrawing keeps the monitoring (DOM-071), and a new request then
		// repeats neither the monitoring nor its events.
		if _, err := app.WithdrawUserRequest(httpapi.WithPrincipal(ctx, member), first.Body.Id, gen.WithdrawUserRequestParams{IdempotencyKey: "w", IfMatch: first.ETag}); err != nil {
			t.Fatal(err)
		}
		monitored := state()
		status(member, "after", one[2], gen.UserRequestStatusApproved)
		if got := state(); got[4] != monitored[4] || got[5] != monitored[5] || got[6] != monitored[6] {
			t.Fatalf("repeated monitoring: %v, was %v", got, monitored)
		}

		// A conflict on the last season undoes the earlier work of a whole series.
		two := ingest()
		conflict := c.Follow.Create().SetEntityID(two[3]).SetSlotDefinitionID(tv.MonitoringSlotID).SetAdmission("all").SetMonitor("none").SetSearchOnAdd(false).SaveX(ctx)
		refused(member, "two", two[0], "conflict")
		c.Follow.DeleteOne(conflict).ExecX(ctx)
		if res := status(member, "two", two[0], gen.UserRequestStatusApproved); res.Body.QuotaUnits != 2 {
			t.Fatalf("whole series: %+v", res.Body)
		}
		stub := ingest()
		c.Entity.UpdateOneID(stub[2]).SetCatalogState("stub").SaveX(ctx)
		refused(member, "stub", stub[2], "conflict")

		// The slot policy uses roles whose own scope contains the target. A mask
		// limits the credential's permissions, not the roles of its user.
		status(as(grant("requester")), "requester", ingest()[2], gen.UserRequestStatusPending)
		masked := member
		masked.Cap = []string{"request:create"}
		status(masked, "masked", ingest()[2], gen.UserRequestStatusApproved)
		c.LibraryGroup.Create().SetID("tv").SetName("TV").SetNameFolded("tv").SaveX(ctx)
		c.LibraryGroupMember.Create().SetRootFolderID(tv.MonitoringRootID).SetLibraryGroupID("tv").SaveX(ctx)
		status(as(grant("requester", "tv"), grant("member", "other")), "role elsewhere", one[3], gen.UserRequestStatusPending)
		if err := c.Intent.Update().Where(intent.OriginEQ(intent.OriginUserRequest)).Where(intent.StatusEQ("pending")).SetStatus("declined").SetDecidedBy("alice").SetDecidedAt(app.clock()).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		status(as(grant("requester", "other"), grant("member", "tv")), "role here", one[3], gen.UserRequestStatusApproved)
		// A series without a placement stays hidden from a library-scoped role.
		refused(as(grant("member", "tv")), "unplaced", ingest()[2], "not_found")

		// Another default slot leaves this one to Manager and above.
		c.SlotDefinition.UpdateOneID(tv.MonitoringSlotID).SetDefaultForRequests(false).ExecX(ctx)
		c.SlotDefinition.Create().SetID("tv-uhd").SetName("UHD").SetMediaKind("tv").SetQualityFamily("video").SetScoreDomain("tv").SetDiscriminator("UHD").SetDefaultForRequests(true).SaveX(ctx)
		if err := app.tvMonitoringRoot().EnsureRequestSlot(ctx); err != nil {
			t.Fatal(err)
		}
		three := ingest()
		refused(member, "three", three[2], "slot_not_requestable")
		status(as(grant("manager")), "three", three[2], gen.UserRequestStatusApproved)

		if c.TVSearch.Query().CountX(ctx) != 0 || c.Download.Query().CountX(ctx) != 0 {
			t.Fatal("auto-approval started acquisition")
		}
	})
}
