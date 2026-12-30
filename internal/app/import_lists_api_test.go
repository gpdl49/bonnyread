package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/exclusion"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

func problemCode(err error) string {
	var p *httpapi.Problem
	if errors.As(err, &p) {
		return p.Code
	}
	return ""
}

func TestImportListAPI(t *testing.T) {
	checkPlatformEngines(t, testImportListAPI)
}

// The import-list, intent, exclusion and Title removal endpoints
// (DOM-055, DOM-094–097, OPN-040, OPN-041).
func testImportListAPI(t *testing.T, config store.DatabaseConfig) {
	f := newTVImportFixture(t, config)
	db := f.app.store
	c := db.Catalog
	c.User.Create().SetID("boss").SetKind("human").SetUsername("boss").SetUsernameFolded("boss").SetRole("owner").SaveX(t.Context())
	ctx := httpapi.WithPrincipal(t.Context(), access.Principal{UserID: "boss", Grants: []string{"*"}, CredentialKind: access.CredentialSession, CredentialID: "test"})
	app := f.app
	series, _, err := tvcatalog.IngestTVSeries(ctx, db, model.TVCatalogSeries{TVDBID: 710, Title: "An API Series", Seasons: []model.TVCatalogSeason{
		{TVDBID: 712, Number: 1, Episodes: []model.TVCatalogEpisode{{TVDBID: 801, Number: 1}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	server := &listServer{}
	server.set(200, `[{"tvdbId":710}]`)
	importListHTTP = server
	t.Cleanup(func() { importListHTTP = nil })

	providers, err := app.ListImportListProviders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	available := map[string]bool{}
	for _, p := range providers {
		available[p.Name] = p.Available
	}
	if !available["custom_json"] || available["trakt"] {
		t.Fatalf("providers = %+v", providers)
	}

	settings := map[string]any{"url": "https://lists.invalid/api.json"}
	slots := []gen.ImportListSlotTemplate{{SlotDefinitionId: tv.MonitoringSlotID}}
	manual, deleteFiles := gen.ImportListApprovalManual, gen.ImportListRetractionRemoveDeleteFiles
	input := gen.ImportListInput{Name: "API shows", Provider: "custom_json", MediaKind: gen.ImportListInputTV, Settings: &settings,
		SlotTemplates: &slots, Approval: &manual, Retraction: &deleteFiles}
	if _, err := app.CreateImportList(ctx, input); problemCode(err) != "import_list_invalid" {
		t.Fatalf("remove_delete_files list = %v", err)
	}
	input.Retraction = nil
	list, err := app.CreateImportList(ctx, input)
	if err != nil || list.Approval != gen.ImportListApprovalManual || list.Retraction != gen.ImportListRetractionNone ||
		list.SyncIntervalSeconds != 86400 || list.LastFetchOk.IsSpecified() && !list.LastFetchOk.IsNull() {
		t.Fatalf("created = %+v, %v", list, err)
	}
	changed := input
	changed.MediaKind = gen.ImportListInputMovie
	if _, err := app.ReplaceImportList(ctx, list.Id, changed); problemCode(err) != "import_list_invalid" {
		t.Fatalf("kind change = %v", err)
	}
	if _, err := app.GetImportList(ctx, 999999); problemStatus(err) != http.StatusNotFound {
		t.Fatalf("missing list = %v", err)
	}
	queued, err := app.QueueImportListSync(ctx)
	if err != nil || queued.JobId == 0 {
		t.Fatalf("queued = %+v, %v", queued, err)
	}

	// A manual list creates a pending intent; an exclusion blocks approval.
	if _, err := app.SyncImportLists(ctx, true); err != nil {
		t.Fatal(err)
	}
	pending := gen.IntentStatusPending
	intents, err := app.ListImportListIntents(ctx, gen.ListImportListIntentsParams{Status: &pending, ImportListId: &list.Id})
	if err != nil || len(intents) != 1 || intents[0].ListEntryRef.MustGet() != "tvdb:series:710" {
		t.Fatalf("pending intents = %+v, %v", intents, err)
	}
	ref := "tvdb:series:710"
	ex, err := app.CreateExclusion(ctx, gen.ExclusionInput{ExternalRef: &ref, AppliesTo: gen.ExclusionAppliesToAutoAdds})
	if err != nil || ex.ExternalRef.MustGet() != ref || ex.CreatedBy.MustGet() != "boss" {
		t.Fatalf("exclusion = %+v, %v", ex, err)
	}
	if _, err := app.CreateExclusion(ctx, gen.ExclusionInput{ExternalRef: &ref, AppliesTo: gen.ExclusionAppliesToBoth}); problemCode(err) != "exclusion_exists" {
		t.Fatalf("duplicate exclusion = %v", err)
	}
	bad := "tvdb:nope:1"
	if _, err := app.CreateExclusion(ctx, gen.ExclusionInput{ExternalRef: &bad, AppliesTo: gen.ExclusionAppliesToBoth}); problemCode(err) != "exclusion_invalid" {
		t.Fatalf("invalid exclusion = %v", err)
	}
	if _, err := app.DecideImportListIntent(ctx, intents[0].Id, true, ""); problemCode(err) != "intent_excluded" {
		t.Fatalf("excluded approval = %v", err)
	}
	if err := app.DeleteExclusion(ctx, ex.Id); err != nil {
		t.Fatal(err)
	}
	if all, err := app.ListExclusions(ctx); err != nil || len(all) != 0 {
		t.Fatalf("exclusions = %+v, %v", all, err)
	}
	approved, err := app.DecideImportListIntent(ctx, intents[0].Id, true, "")
	if err != nil || approved.Status != gen.IntentStatusApproved || approved.DecidedBy.MustGet() != "boss" {
		t.Fatalf("approved = %+v, %v", approved, err)
	}
	if _, err := app.DecideImportListIntent(ctx, intents[0].Id, false, "late"); problemCode(err) != "intent_state_conflict" {
		t.Fatalf("second decision = %v", err)
	}
	if _, err := app.SyncImportLists(ctx, true); err != nil {
		t.Fatal(err)
	}
	owner := c.Title.Query().Where(title.EntityIDEQ(series.ID)).OnlyX(ctx)

	// A second manual list's entry is declined with a reason.
	input.Name = "More shows"
	second, err := app.CreateImportList(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.SyncImportLists(ctx, true); err != nil {
		t.Fatal(err)
	}
	intents, err = app.ListImportListIntents(ctx, gen.ListImportListIntentsParams{ImportListId: &second.Id})
	if err != nil || len(intents) != 1 {
		t.Fatalf("second list intents = %+v, %v", intents, err)
	}
	declined, err := app.DecideImportListIntent(ctx, intents[0].Id, false, "not for us")
	if err != nil || declined.Status != gen.IntentStatusDeclined || declined.DeclineReason.MustGet() != "not for us" {
		t.Fatalf("declined = %+v, %v", declined, err)
	}

	// Deleting the first list leaves the Title without an active intent.
	if err := app.DeleteImportList(ctx, list.Id); err != nil {
		t.Fatal(err)
	}
	orphans, err := app.ListTitlesWithoutIntent(ctx)
	if err != nil || !containsRef(orphans, owner.ID) {
		t.Fatalf("titles without intent = %+v, %v", orphans, err)
	}
	movieOnly := httpapi.WithPrincipal(t.Context(), access.Principal{UserID: "boss", CredentialKind: access.CredentialSession, CredentialID: "test", Assignments: []access.Assignment{
		{Grants: []string{"library:read", "library:delete"}, Kinds: []string{access.KindMovie}, Ownership: access.OwnershipAny}}})
	if orphans, err := app.ListTitlesWithoutIntent(movieOnly); err != nil || containsRef(orphans, owner.ID) {
		t.Fatalf("out-of-scope titles = %+v, %v", orphans, err)
	}
	if err := app.RemoveLibraryTitle(movieOnly, owner.ID, gen.RemoveLibraryTitleParams{}); problemStatus(err) != http.StatusNotFound {
		t.Fatalf("out-of-scope removal = %v", err)
	}

	// DOM-055: the file retirement option and an exclusion can be used together.
	placement := c.TitleSlot.Query().Where(titleslot.TitleIDEQ(owner.ID)).OnlyX(ctx)
	episode, err := db.TVEpisodeByTVDBID(ctx, 801)
	if err != nil {
		t.Fatal(err)
	}
	rel := filepath.ToSlash(filepath.Join(placement.Path, "An API Series - S01E01.mkv"))
	writeTree(t, f.library, map[string]string{rel: "episode"})
	if err := db.Transact(ctx, func(tx *store.Tx) error {
		_, err := tvcatalog.RecordTVFileInPlace(ctx, tx, tvcatalog.TVFileInput{
			RootID: tv.MonitoringRootID, Path: rel, SizeBytes: 7, Source: catalogfile.SourceImport,
			TitleSlotID: placement.ID, EpisodeIDs: []int64{episode.ID},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	yes := true
	auto := gen.ExclusionAppliesToAutoAdds
	if err := app.RemoveLibraryTitle(ctx, owner.ID, gen.RemoveLibraryTitleParams{DeleteFiles: &yes, Exclude: &auto}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.library, filepath.FromSlash(rel))); !os.IsNotExist(err) {
		t.Fatalf("title file still exists: %v", err)
	}
	if c.CatalogFile.Query().Where(catalogfile.PathEQ(rel)).ExistX(ctx) {
		t.Fatal("deleted file still in the catalog")
	}
	if c.Title.Query().Where(title.IDEQ(owner.ID)).ExistX(ctx) {
		t.Fatal("title still exists")
	}
	row := c.Exclusion.Query().Where(exclusion.EntityIDEQ(series.ID)).OnlyX(ctx)
	if row.AppliesTo != exclusion.AppliesToAutoAdds || row.Reason != exclusion.ReasonRemovedWithExclusion {
		t.Fatalf("removal exclusion = %+v", row)
	}
	if err := app.RemoveLibraryTitle(ctx, owner.ID, gen.RemoveLibraryTitleParams{}); problemStatus(err) != http.StatusNotFound {
		t.Fatalf("second removal = %v", err)
	}
}

func containsRef(refs []gen.LibraryTitleRef, id int64) bool {
	for _, r := range refs {
		if r.TitleId == id {
			return true
		}
	}
	return false
}
