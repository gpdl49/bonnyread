package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestTVSeasonSearchRecommendations(t *testing.T) {
	checkPlatformEngines(t, checkTVSeasonSearchRecommendations)
}

func checkTVSeasonSearchRecommendations(t *testing.T, database store.DatabaseConfig) {
	const (
		pack   = "Quiet.Harbor.S01.1080p.WEB-DL.H264-Test"
		pair   = "Quiet.Harbor.S01E01E02.1080p.WEB-DL.H264-Test"
		pilot  = "Quiet.Harbor.S01E01.1080p.BluRay.H264-Test"
		second = "Quiet.Harbor.S01E02.1080p.WEB-DL.H264-Test"
	)
	var requests atomic.Int32
	newIndexer := func(structured bool) *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			q := r.URL.Query()
			if q.Get("t") == "caps" {
				mode := `<search available="yes" supportedParams="q"/>`
				if structured {
					mode = `<tv-search available="yes" supportedParams="q,tvdbid,season,ep"/>`
				}
				fmt.Fprintf(w, `<caps><limits max="100"/><searching>%s</searching><categories><category id="5000" name="TV"><subcat id="5040" name="HD"/></category></categories></caps>`, mode)
				return
			}
			valid := q.Get("apikey") == syntheticIndexerKey && !q.Has("ep") && q.Get("cat") == "5000,5040"
			if structured {
				valid = valid && q.Get("t") == "tvsearch" && q.Get("tvdbid") == "101" && q.Get("season") == "1" && !q.Has("q")
			} else {
				valid = valid && q.Get("t") == "search" && q.Get("q") == "Quiet Harbor S01" && !q.Has("season")
			}
			if !valid {
				t.Errorf("unexpected request type or search scope: t=%q, tvdbid=%q, season=%q, q=%q, cat=%q",
					q.Get("t"), q.Get("tvdbid"), q.Get("season"), q.Get("q"), q.Get("cat"))
				w.WriteHeader(http.StatusBadRequest)
				return
			}

			fmt.Fprint(w, `<rss><channel>`)
			item := func(id, name, attrs string) {
				fmt.Fprintf(w, `<item><guid>%s</guid><title>%s</title><enclosure url="/api?t=get&amp;id=%s&amp;apikey=%s" length="1000000"/>%s</item>`,
					id, name, id, syntheticIndexerKey, attrs)
			}
			const hd = `<attr name="category" value="5040"/>`
			item("shared-pack", pack, hd)
			item("shared-pack", pack, hd) // Deduplicate within one indexer only.
			if structured {
				item("pair", pair, hd)
				item("pilot", pilot, hd)
				item("second", second, hd)
				item("another-series", "Quiet.Harbor.North.S01.1080p.WEB-DL.H264-Test", hd)
				item("wrong-season", "Quiet.Harbor.S02.1080p.WEB-DL.H264-Test", hd)
				item("unknown-episode", "Quiet.Harbor.S01E03E04.1080p.WEB-DL.H264-Test", hd)
				item("ambiguous", "Quiet.Harbor.S01-S02.1080p.WEB-DL.H264-Test", hd)
				item("conflicting-id", "Quiet.Harbor.S01E03.1080p.WEB-DL.H264-Test", hd+`<attr name="tvdbid" value="999"/>`)
				item("wrong-category", "Quiet.Harbor.S01E03.720p.WEB-DL.H264-Test", `<attr name="category" value="2000"/>`)
			}
			fmt.Fprint(w, `</channel></rss>`)
		}))
		t.Cleanup(server.Close)
		return server
	}
	structured, text := newIndexer(true), newIndexer(false)
	h := openIdentityApp(t, func(config *Config) {
		config.Database = database
		config.TVLibraryDir = filepath.Join(filepath.Dir(config.LibraryDir), "television")
		if err := os.Mkdir(config.TVLibraryDir, 0700); err != nil {
			t.Fatal(err)
		}
	})
	app := h.core
	ctx := httpapi.WithPrincipal(t.Context(), access.Principal{UserID: "fixture-owner", Grants: []string{"*"}})
	db := app.store.Catalog
	aired := "2021-01-03"
	series, _, err := tvcatalog.IngestTVSeries(ctx, app.store, model.TVCatalogSeries{
		TVDBID: 101, Title: "Quiet Harbor", Airing: metadatarepo.TVDBAiring{OriginalCountry: "US", AirsTime: "20:00"},
		Seasons: []model.TVCatalogSeason{{TVDBID: 201, Number: 1, Episodes: []model.TVCatalogEpisode{
			{TVDBID: 301, Title: "Pilot", Number: 1, AirDate: &aired},
			{TVDBID: 302, Title: "Second", Number: 2, AirDate: &aired},
			{TVDBID: 303, Title: "Third", Number: 3, AirDate: &aired},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	season, err := app.store.TVSeason(ctx, series.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	rows := db.EpisodeInfo.Query().Where(episodeinfo.SeasonIDEQ(season.ID)).Order(episodeinfo.ByEpisodeNumber()).AllX(ctx)
	for _, row := range rows {
		db.Item.UpdateOneID(row.ID).SetRuntimeMin(42).SaveX(ctx)
		if _, err := app.setTVEpisodeMonitoring(ctx, strconv.FormatInt(series.ID, 10), strconv.FormatInt(row.ID, 10), true); err != nil {
			t.Fatal(err)
		}
	}
	slot := func(episode int) int64 {
		return db.ItemSlot.Query().Where(itemslot.ItemIDEQ(rows[episode-1].ID)).OnlyIDX(ctx)
	}
	placement := db.TitleSlot.Query().OnlyX(ctx)
	db.QualityProfile.UpdateOneID(placement.QualityProfileID).SetItems([]model.QualityProfileItem{
		{Name: "WEBDL-1080p", Qualities: []string{"WEBDL-1080p"}, Allowed: true},
		{Name: "Bluray-1080p", Qualities: []string{"Bluray-1080p"}, Allowed: true},
	}).SetCutoff("Bluray-1080p").SaveX(ctx)
	configure := func(server *httptest.Server, name string, priority int) string {
		t.Helper()
		index, _, err := app.CreateIndexer(t.Context(), gen.IndexerCreate{Name: name, Driver: gen.IndexerDriver("newznab"),
			BaseUrl: server.URL, ApiKey: nullable.NewNullableWithValue(syntheticIndexerKey), Priority: &priority})
		if err != nil {
			t.Fatal(err)
		}
		return index.Id.String()
	}
	bestID := configure(structured, "Synthetic structured TV", 1)
	textID := configure(text, "Synthetic text TV", 2)

	search := func() evaluation.SeasonSearchResult {
		t.Helper()
		result, err := app.tvSearch().SearchSeason(ctx, placement.ID, season.ID, placement.RootFolderID)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Indexers) != 2 {
			t.Fatalf("expected two indexer results, got %d", len(result.Indexers))
		}
		for _, source := range result.Indexers {
			if source.Outcome.Outcome != "ok" {
				t.Fatalf("indexer %s: %+v", source.IndexerID, source.Outcome)
			}
		}
		return result
	}
	candidate := func(result evaluation.SeasonSearchResult, indexerID, name string) evaluate.Decision {
		t.Helper()
		for _, source := range result.Indexers {
			if source.IndexerID != indexerID {
				continue
			}
			for _, release := range source.Candidates {
				if release.Title == name {
					return release.Decision
				}
			}
		}
		t.Fatalf("missing release %s from %s", name, indexerID)
		return evaluate.Decision{}
	}
	requireFinding := func(decision evaluate.Decision, code evaluate.Code, outcome evaluate.Outcome) {
		t.Helper()
		if !slices.ContainsFunc(decision.Findings, func(f evaluate.Finding) bool { return f.Code == code && f.Outcome == outcome }) {
			t.Fatalf("expected %s/%s for %s, got %+v", code, outcome, decision.ReleaseID, decision.Findings)
		}
	}
	requireSelection := func(result evaluation.SeasonSearchResult, releaseID string, gain []int) {
		t.Helper()
		var selected []evaluate.Decision
		for _, choice := range result.Selection {
			if choice.Selected {
				selected = append(selected, choice.Decision)
			}
		}
		if len(selected) != 1 || selected[0].ReleaseID != releaseID || !slices.Equal(selected[0].Gain, gain) {
			t.Fatalf("expected %s with gain %v, got %+v", releaseID, gain, selected)
		}
	}

	initial := search()
	bestPack := candidate(initial, bestID, pack)
	otherPack := candidate(initial, textID, pack)
	if bestPack.ReleaseID == otherPack.ReleaseID || !strings.HasPrefix(bestPack.ReleaseID, "managed:"+bestID+":") {
		t.Fatal("the same provider GUID must retain a distinct identity per indexer")
	}
	if bestPack.Verdict != evaluate.Accept {
		t.Fatalf("expected eligible pack, got %+v", bestPack)
	}
	requireSelection(initial, bestPack.ReleaseID, []int{1, 2, 3})
	requireFallback := func(releaseID string, code evaluate.Code) {
		t.Helper()
		for _, choice := range initial.Selection {
			if choice.Decision.ReleaseID == releaseID && choice.Fallback && !choice.Selected {
				requireFinding(choice.Decision, code, evaluate.Defer)
				return
			}
		}
		t.Fatalf("missing fallback for %s", releaseID)
	}
	requireFallback(otherPack.ReleaseID, evaluate.DominatedBy)
	requireFallback(candidate(initial, bestID, pilot).ReleaseID, evaluate.SupersededBy)
	for _, name := range []string{
		"Quiet.Harbor.North.S01.1080p.WEB-DL.H264-Test", "Quiet.Harbor.S02.1080p.WEB-DL.H264-Test",
		"Quiet.Harbor.S01E03E04.1080p.WEB-DL.H264-Test", "Quiet.Harbor.S01-S02.1080p.WEB-DL.H264-Test",
		"Quiet.Harbor.S01E03.1080p.WEB-DL.H264-Test",
	} {
		if d := candidate(initial, bestID, name); d.Matched || d.Verdict != evaluate.Reject {
			t.Fatalf("unexpected match for %s: %+v", name, d)
		}
	}

	// A pack that would upgrade the first episode is no longer a season
	// recommendation. The equivalent single remains available.
	lower := db.CatalogFile.Create().SetTitleSlotID(placement.ID).SetRootFolderID(placement.RootFolderID).
		SetPath("Quiet.Harbor.S01E01.720p.WEB-DL.mkv").SetSizeBytes(1000000).SaveX(ctx)
	db.CatalogFileLink.Create().SetFileID(lower.ID).SetItemSlotID(slot(1)).ExecX(ctx)
	upgrade := search()
	requireFinding(candidate(upgrade, bestID, pack), tvcatalog.TVPackCoveredGain, evaluate.Fail)
	if slices.ContainsFunc(upgrade.Selection, func(pick evaluate.TVSelection) bool {
		return pick.Selected && pick.Decision.ReleaseID == bestPack.ReleaseID
	}) {
		t.Fatal("a pack with a covered gain was recommended")
	}
	db.CatalogFile.DeleteOneID(lower.ID).ExecX(ctx)

	// A catalog file and an active TV download independently constrain gains.
	file := db.CatalogFile.Create().SetTitleSlotID(placement.ID).SetRootFolderID(placement.RootFolderID).
		SetPath(pilot + ".mkv").SetSizeBytes(1000000).SaveX(ctx)
	db.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(slot(1)).SaveX(ctx)
	activeSlot := db.ItemSlot.GetX(ctx, slot(2))
	active := db.Download.Create().SetID("existing-second").
		SetReleaseID(candidate(initial, bestID, second).ReleaseID).SetIndexerID(bestID).
		SetReleaseTitle("Quiet.Harbor.S01E02.1080p.BluRay.H264-Test").SetNzbURL(structured.URL + "/api?t=get&id=existing").
		SaveX(ctx)
	db.DownloadTarget.Create().SetDownloadID(active.ID).SetItemID(activeSlot.ItemID).
		SetSlotDefinitionID(activeSlot.SlotDefinitionID).SetItemSlotID(activeSlot.ID).ExecX(ctx)
	blocked := search()
	if len(blocked.Selection) != 0 {
		t.Fatalf("All policy should leave no selectable candidate: %+v", blocked.Selection)
	}
	requireFinding(candidate(blocked, bestID, pack), evaluate.PackBelowThreshold, evaluate.Fail)
	for _, name := range []string{pilot, second} {
		d := candidate(blocked, bestID, name)
		if d.Verdict != evaluate.Reject || !slices.ContainsFunc(d.Findings, func(f evaluate.Finding) bool {
			return f.Stage == evaluate.StageIncumbent && f.Outcome == evaluate.Fail
		}) {
			t.Fatalf("expected incumbent rejection for %s: %+v", name, d)
		}
	}
	db.TitleSlot.UpdateOneID(placement.ID).SetPackPolicyOverride(map[string]any{"policy": "threshold", "percent": 33}).SaveX(ctx)
	partial := search()
	requireSelection(partial, bestPack.ReleaseID, []int{3})
	if !slices.Equal(candidate(partial, bestID, pack).Episodes, []int{1, 2, 3}) {
		t.Fatal("the pack's full payload must survive when gain is restricted")
	}

	// Imported history is reported by exact managed release identity
	// independently of the file association.
	db.Download.UpdateOneID(active.ID).SetPhase(download.PhaseImporting).ExecX(ctx) // DLD-042: through importing
	db.Download.UpdateOneID(active.ID).SetPhase(download.PhaseImported).
		SetAddIntent(true).SetRootFolderID(placement.RootFolderID).SetSourcePath("staged/second.mkv").
		SetLibraryPath("second.mkv").SetSha256(strings.Repeat("a", 64)).SetSizeBytes(1000000).SaveX(ctx)
	afterImport := search()
	requireFinding(candidate(afterImport, bestID, second), evaluate.AlreadyImported, evaluate.Fail)
	requireSelection(afterImport, bestPack.ReleaseID, []int{2, 3})

	db.Item.UpdateOneID(rows[2].ID).SetReleaseAt(app.clock().AddDate(0, 0, 1)).SaveX(ctx)
	future := search()
	requireFinding(candidate(future, bestID, pack), evaluate.FullSeasonNotAired, evaluate.Fail)

	db.Item.UpdateOneID(rows[2].ID).SetReleaseAt(app.clock().AddDate(0, 0, -1)).SaveX(ctx)
	db.ItemSlot.UpdateOneID(slot(3)).SetMonitored(false).SaveX(ctx)
	narrow := search()
	requireFinding(candidate(narrow, bestID, pack), evaluate.NotMonitored, evaluate.Fail)

	if db.TVSearch.Query().CountX(ctx) != 0 || db.IndexerSearch.Query().CountX(ctx) != 0 ||
		db.GrabDecision.Query().CountX(ctx) != 0 || db.PendingGrab.Query().CountX(ctx) != 0 ||
		db.Download.Query().CountX(ctx) != 1 || db.CatalogFileLink.Query().CountX(ctx) != 1 {
		t.Fatal("season recommendations must leave search, grab, download and file records untouched")
	}

	before := requests.Load()
	wrongScope := httpapi.WithPrincipal(ctx, access.Principal{UserID: "other", Grants: []string{tv.SearchPermission},
		Assignments: []access.Assignment{{Grants: []string{tv.SearchPermission}, Kinds: []string{access.KindTV}, LibraryGroups: []string{"other"}}}})
	requireNotFound := func(_ evaluation.SeasonSearchResult, err error) {
		t.Helper()
		var p *httpapi.Problem
		if !errors.As(tvProblem(err), &p) || p.Status != http.StatusNotFound {
			t.Fatalf("expected a hidden or unrelated season to return 404, got %v", err)
		}
	}
	requireNotFound(app.tvSearch().SearchSeason(wrongScope, placement.ID, season.ID, placement.RootFolderID))
	requireNotFound(app.tvSearch().SearchSeason(ctx, placement.ID, series.ID, placement.RootFolderID))
	db.Title.UpdateOneID(placement.TitleID).SetSeriesType(title.SeriesTypeDaily).SaveX(ctx)
	var conflict *httpapi.Problem
	_, err = app.tvSearch().SearchSeason(ctx, placement.ID, season.ID, placement.RootFolderID)
	if !errors.As(tvProblem(err), &conflict) || conflict.Status != http.StatusConflict || requests.Load() != before {
		t.Fatalf("invalid scope or numbering must stop before indexer access: %v", err)
	}
}
