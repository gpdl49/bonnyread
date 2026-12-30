package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	libraryrepo "github.com/gpdl49/bonnyread/internal/domain/library/repo"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"
	"github.com/gpdl49/bonnyread/internal/domain/library"
	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/exclusion"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importlist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type listServer struct {
	mu     sync.Mutex
	status int
	body   string
}

func (s *listServer) set(status int, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.body = status, body
}

func (s *listServer) Do(*http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &http.Response{StatusCode: s.status, Body: io.NopCloser(strings.NewReader(s.body))}, nil
}

func TestImportListSync(t *testing.T) {
	checkPlatformEngines(t, testImportListSync)
}

// A custom_json TV list adds and fulfils its series like an all-preset
// request, a failed fetch never retracts, and a vanished entry is retracted
// by the list's policy (Flow 4.6, DOM-068, DOM-094).
func testImportListSync(t *testing.T, config store.DatabaseConfig) {
	ctx := t.Context()
	f := newTVImportFixture(t, config)
	db := f.app.store
	c := db.Catalog
	series, _, err := tvcatalog.IngestTVSeries(ctx, db, model.TVCatalogSeries{TVDBID: 510, Title: "A Listed Series", Seasons: []model.TVCatalogSeason{
		{TVDBID: 512, Number: 1, Episodes: []model.TVCatalogEpisode{{TVDBID: 601, Number: 1}, {TVDBID: 602, Number: 2}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	server := &listServer{}
	importListHTTP = server
	t.Cleanup(func() { importListHTTP = nil })

	var list int64
	if err := db.Transact(ctx, func(tx *store.Tx) error {
		row, err := libraryrepo.CreateImportList(ctx, tx, libraryrepo.ImportListInput{Name: "Shows", Provider: "custom_json", MediaKind: "tv", Enabled: true,
			Settings: map[string]any{"url": "https://lists.invalid/shows.json"}, Retraction: importlist.RetractionUnmonitor,
			SlotTemplates: []model.ImportListSlotTemplate{{SlotDefinitionID: tv.MonitoringSlotID}}})
		if row != nil {
			list = row.ID
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	server.set(200, `[{"tvdbId":510,"title":"A Listed Series"},{"tvdbId":99999}]`)
	report, err := f.app.SyncImportLists(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if !report.Retracted || report.Fulfilled != 1 || report.Waiting != 1 || report.Lists[list] != (libraryrepo.ListSyncCounts{Entries: 2, Intents: 2}) {
		t.Fatalf("first sync = %+v", report)
	}
	owner := c.Title.Query().Where(title.EntityIDEQ(series.ID)).OnlyX(ctx)
	row := c.Intent.Query().Where(intent.ImportListIDEQ(list), intent.ListEntryRefEQ("tvdb:series:510")).OnlyX(ctx)
	if row.Status != intent.StatusApproved || row.FulfilledAt == nil || row.TitleID == nil || *row.TitleID != owner.ID {
		t.Fatalf("list intent = %+v", row)
	}
	waiting := c.Intent.Query().Where(intent.ImportListIDEQ(list), intent.ListEntryRefEQ("tvdb:series:99999")).OnlyX(ctx)
	if waiting.FulfilledAt != nil || waiting.TitleID != nil || c.Entity.GetX(ctx, *waiting.EntityID).CatalogState != "stub" {
		t.Fatalf("unknown series did not wait on a stub: %+v", waiting)
	}
	if n := c.Intent.Query().Where(intent.TitleIDEQ(owner.ID), intent.OriginEQ(intent.OriginManual)).CountX(ctx); n != 0 {
		t.Errorf("list fulfilment recorded %d manual intents", n)
	}
	monitored := func() int {
		return c.ItemSlot.Query().Where(itemslot.MonitoredEQ(true), itemslot.HasTitleSlotWith(titleslot.TitleIDEQ(owner.ID))).CountX(ctx)
	}
	if monitored() != 2 {
		t.Fatalf("monitored episodes = %d", monitored())
	}
	// Not due yet: nothing is fetched.
	if report, err := f.app.SyncImportLists(ctx, false); err != nil || len(report.Lists) != 0 {
		t.Fatalf("undue sync = %+v %v", report, err)
	}

	server.set(500, "down")
	report, err = f.app.SyncImportLists(ctx, true)
	if err != nil || report.Retracted || report.Failed[list] == "" {
		t.Fatalf("failed sync = %+v %v", report, err)
	}
	if got := c.ImportList.GetX(ctx, list); got.LastFetchOk || got.LastFetchError == nil {
		t.Errorf("fetch status = %+v", got)
	}
	if c.Intent.GetX(ctx, row.ID).Status != intent.StatusApproved || monitored() != 2 {
		t.Fatal("a failed fetch retracted")
	}

	server.set(200, `[]`)
	report, err = f.app.SyncImportLists(ctx, true)
	if err != nil || !report.Retracted || len(report.Outcomes) != 1 || report.Outcomes[0].Effect != library.RetractionUnmonitor {
		t.Fatalf("retracting sync = %+v %v", report, err)
	}
	if c.Intent.GetX(ctx, row.ID).Status != intent.StatusWithdrawn || monitored() != 0 {
		t.Errorf("retraction left %d monitored episodes", monitored())
	}
	ids, err := libraryrepo.TitlesWithoutActiveIntent(ctx, db)
	if err != nil || len(ids) == 0 || !containsID(ids, owner.ID) {
		t.Errorf("retracted title not in the no-active-intent filter: %v %v", ids, err)
	}

	// DOM-097: an exclusion for user requests refuses a request.
	all, search := request.RequestPresetAll, false
	if err := db.Transact(ctx, func(tx *store.Tx) error {
		if _, err := libraryrepo.CreateExclusion(ctx, tx, libraryrepo.ExclusionInput{EntityID: series.ID, AppliesTo: exclusion.AppliesToUserRequests}); err != nil {
			return err
		}
		err := f.app.requests.CheckSupport(ctx, tx, "alice", request.Scope{Kind: "tv", SlotID: tv.MonitoringSlotID, EntityID: series.ID},
			requestpolicy.CreateUserRequest{Preset: &all, SearchOnFulfil: &search})
		var p *httpapi.Problem
		if !errors.As(requestapi.DomainProblem(err), &p) || p.Code != "request_excluded" {
			t.Errorf("excluded request = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func containsID(ids []int64, id int64) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}
