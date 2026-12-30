package app

import (
	"errors"
	"strconv"
	"testing"
	"time"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

// The queue, history, failure count and redownload work per (item, slot)
// target: a Download feeding two slots appears in the queue of each, and a
// redownload is queued for one pair behind the recurrence guard (DLD-048,
// DLD-093).
func TestDownloadTargetViews(t *testing.T) { checkPlatformEngines(t, checkDownloadTargetViews) }

func checkDownloadTargetViews(t *testing.T, database store.DatabaseConfig) {
	h := openIdentityApp(t, func(config *Config) { config.Database = database })
	core := h.core
	ctx := t.Context()
	login, err := core.Login(ctx, "fixture-owner", identityPassword)
	if err != nil {
		t.Fatal(err)
	}
	principal, err := core.Authenticate(ctx, access.CredentialSession, login.Token)
	if err != nil {
		t.Fatal(err)
	}
	ctx = httpapi.WithPrincipal(ctx, principal)
	catalog := core.store.Catalog
	movie := newTestMovie(t, core.store, moviecatalog.MovieInput{Title: "Lantern Harbor", Year: 2024})
	first := catalog.ItemSlot.GetX(ctx, movie.ItemSlotID)
	placement := catalog.TitleSlot.GetX(ctx, first.TitleSlotID)
	const uhd = "movie-uhd-fixture"
	catalog.SlotDefinition.Create().SetID(uhd).SetName("UHD fixture").SetMediaKind(slotdefinition.MediaKindMovie).
		SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("movie").SetDiscriminator("UHD").ExecX(ctx)
	uhdPlacement := catalog.TitleSlot.Create().SetTitleID(placement.TitleID).SetSlotDefinitionID(uhd).
		SetRootFolderID(placement.RootFolderID).SetPath(placement.Path + " UHD").SetQualityProfileID(placement.QualityProfileID).SaveX(ctx)
	second := catalog.ItemSlot.Create().SetItemID(movie.ID).SetTitleSlotID(uhdPlacement.ID).SetSlotDefinitionID(uhd).SetMonitored(true).SaveX(ctx)

	create := func(id string, phase download.Phase, slots ...int64) *ent.Download {
		t.Helper()
		row := catalog.Download.Create().SetID(id).SetReleaseID("managed:fixture:" + id).SetReleaseTitle("Lantern.Harbor.2024." + id).
			SetNzbURL("https://indexer.invalid/" + id).SetPhase(phase).SaveX(ctx)
		if err := core.store.Transact(ctx, func(tx *store.Tx) error {
			_, err := downloadrow.AddDownloadTargets(ctx, tx.Catalog, id, slots...)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return row
	}
	fail := func(row *ent.Download) {
		t.Helper()
		row = catalog.Download.GetX(ctx, row.ID)
		if err := core.store.Transact(ctx, func(tx *store.Tx) error {
			return downloadrow.TransitionDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, download.PhaseFailed, "fixture_failure")
		}); err != nil {
			t.Fatal(err)
		}
		// The recurrence window is measured on the harness clock.
		catalog.Download.UpdateOneID(row.ID).SetFailedAt(h.clock.Add(-time.Minute)).ExecX(ctx)
	}
	list := func(view gen.ListDownloadTargetsParamsView, slot string, limit int, cursor string) gen.DownloadTargetPage {
		t.Helper()
		params := gen.ListDownloadTargetsParams{View: &view}
		if slot != "" {
			params.SlotId = &slot
		}
		if limit > 0 {
			params.Limit = &limit
		}
		if cursor != "" {
			params.Cursor = &cursor
		}
		page, err := core.ListDownloadTargets(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	wantProblem := func(err error, code string) {
		t.Helper()
		var p *httpapi.Problem
		if !errors.As(err, &p) || p.Code != code {
			t.Fatalf("got %v, want %s", err, code)
		}
	}
	itemID := strconv.FormatInt(movie.ID, 10)

	shared := create("0190d3c0-0000-7000-8000-000000000001", download.PhaseDownloading, first.ID, second.ID)
	older := create("0190d3c0-0000-7000-8000-000000000002", download.PhaseDownloading, first.ID)
	fail(older)

	// The shared Download is in the queue of both slots.
	queue := list(gen.DownloadTargetsViewQueue, "", 0, "")
	if len(queue.Items) != 2 || queue.Items[0].DownloadId.String() != shared.ID || queue.Items[1].DownloadId.String() != shared.ID ||
		queue.Items[0].SlotId == queue.Items[1].SlotId || queue.Items[0].ItemId != itemID || queue.Items[0].Kind != gen.DownloadTargetKindMovie {
		t.Fatalf("queue = %+v", queue.Items)
	}
	for _, slot := range []string{first.SlotDefinitionID, uhd} {
		page := list(gen.DownloadTargetsViewQueue, slot, 0, "")
		if len(page.Items) != 1 || page.Items[0].DownloadId.String() != shared.ID || page.Items[0].SlotId != slot {
			t.Fatalf("queue of %s = %+v", slot, page.Items)
		}
	}
	// Paging is newest first and the cursor is bound to its view.
	one := list(gen.DownloadTargetsViewQueue, "", 1, "")
	cursor, err := one.NextCursor.Get()
	if err != nil || len(one.Items) != 1 || one.Items[0].SlotId != uhd {
		t.Fatalf("first page = %+v %v", one, err)
	}
	if rest := list(gen.DownloadTargetsViewQueue, "", 1, cursor); len(rest.Items) != 1 || rest.Items[0].SlotId != first.SlotDefinitionID || !rest.NextCursor.IsNull() {
		t.Fatalf("second page = %+v", rest)
	}
	history := gen.DownloadTargetsViewHistory
	if _, err := core.ListDownloadTargets(ctx, gen.ListDownloadTargetsParams{View: &history, Cursor: &cursor}); err == nil {
		t.Fatal("a queue cursor was accepted for history")
	} else {
		wantProblem(err, "cursor_mismatch")
	}

	// History counts failures per (item, slot). A failed target whose slot
	// is still being fetched is not redownloadable.
	past := list(gen.DownloadTargetsViewHistory, "", 0, "")
	if len(past.Items) != 1 || past.Items[0].DownloadId.String() != older.ID || past.Items[0].RecentFailures != 1 ||
		past.Items[0].Redownloadable || past.Items[0].FailedAt == nil || past.Items[0].Phase != gen.DownloadTargetRowPhase(download.PhaseFailed) {
		t.Fatalf("history = %+v", past.Items)
	}
	_, err = core.RedownloadDownloadTarget(ctx, past.Items[0].Id)
	wantProblem(err, "not_redownloadable")
	_, err = core.RedownloadDownloadTarget(ctx, queue.Items[0].Id)
	wantProblem(err, "not_redownloadable")

	fail(shared)
	past = list(gen.DownloadTargetsViewHistory, first.SlotDefinitionID, 0, "")
	if len(past.Items) != 2 || past.Items[0].RecentFailures != 2 || !past.Items[0].Redownloadable || !past.Items[1].Redownloadable {
		t.Fatalf("history of the first slot = %+v", past.Items)
	}
	if uhdPast := list(gen.DownloadTargetsViewHistory, uhd, 0, ""); len(uhdPast.Items) != 1 || uhdPast.Items[0].RecentFailures != 1 {
		t.Fatalf("history of the UHD slot = %+v", uhdPast.Items)
	}
	queued, err := core.RedownloadDownloadTarget(ctx, past.Items[0].Id)
	if err != nil || !queued.Queued {
		t.Fatalf("redownload = %+v %v", queued, err)
	}
	intents := catalog.SearchIntent.Query().Where(searchintent.ItemIDEQ(movie.ID)).AllX(ctx)
	if len(intents) != 1 || intents[0].SlotDefinitionID != first.SlotDefinitionID || intents[0].Lane != searchintent.LaneRedownload ||
		intents[0].Reason != "user_redownload" {
		t.Fatalf("intents = %+v", intents)
	}
	// The pair already has an open intent.
	if again, err := core.RedownloadDownloadTarget(ctx, past.Items[1].Id); err != nil || again.Queued {
		t.Fatalf("repeat redownload = %+v %v", again, err)
	}

	// A third failure in 24 hours trips the recurrence guard until the user
	// acknowledges it.
	third := create("0190d3c0-0000-7000-8000-000000000003", download.PhaseDownloading, first.ID)
	fail(third)
	past = list(gen.DownloadTargetsViewHistory, first.SlotDefinitionID, 0, "")
	if len(past.Items) != 3 || past.Items[0].RecentFailures != 3 || past.Items[0].Redownloadable {
		t.Fatalf("history after a third failure = %+v", past.Items)
	}
	_, err = core.RedownloadDownloadTarget(ctx, past.Items[0].Id)
	wantProblem(err, "recurrence_guard")
	if err := core.AcknowledgeSearchRecurrence(ctx, itemID, first.SlotDefinitionID); err != nil {
		t.Fatal(err)
	}
	if past = list(gen.DownloadTargetsViewHistory, first.SlotDefinitionID, 0, ""); past.Items[0].RecentFailures != 0 || !past.Items[0].Redownloadable {
		t.Fatalf("history after acknowledgement = %+v", past.Items)
	}
	// Once a replacement is terminal, only its own failed row offers Redownload.
	catalog.DownloadTarget.UpdateOneID(past.Items[1].Id).SetOutcome(downloadtarget.OutcomeSuperseded).ExecX(ctx)
	supersededID := past.Items[1].Id
	past = list(gen.DownloadTargetsViewHistory, first.SlotDefinitionID, 0, "")
	if past.Items[1].Id != supersededID || past.Items[1].Redownloadable || !past.Items[0].Redownloadable {
		t.Fatalf("redownload after supersession = %+v", past.Items)
	}
	_, err = core.RedownloadDownloadTarget(ctx, supersededID)
	wantProblem(err, "not_redownloadable")
	if _, err := core.RedownloadDownloadTarget(ctx, 1<<40); err == nil {
		t.Fatal("an unknown target was accepted")
	} else {
		wantProblem(err, "not_found")
	}
}
