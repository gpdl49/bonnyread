package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"time"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/backlog"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/library/wanted"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const tvUpgradeBaseline = "Harbor.Signal.S01E02.720p.WEB-DL-QUAY"

func setEpisodeUpgradeProfile(f tvImportFixture, cutoff string, score int) {
	f.Helper()
	f.app.store.Catalog.Item.UpdateOneID(f.slot.ItemID).SetRuntimeMin(42).ExecX(f.Context())
	f.app.store.Catalog.QualityProfile.UpdateOneID(f.place.QualityProfileID).
		SetItems([]model.QualityProfileItem{
			{Name: "WEBDL-480p", Qualities: []string{"WEBDL-480p"}, Allowed: true},
			{Name: "WEBDL-720p", Qualities: []string{"WEBDL-720p"}, Allowed: true},
			{Name: "WEBDL-1080p", Qualities: []string{"WEBDL-1080p"}, Allowed: true},
		}).SetCutoff(cutoff).SetUpgradesAllowed(true).SetUpgradeUntilScore(score).ExecX(f.Context())
}

func TestTVEpisodeUpgrade(t *testing.T) {
	for _, protocol := range []model.ReleaseProtocol{model.ProtocolUsenet, model.ProtocolTorrent} {
		for _, source := range []string{"backlog", "rss", "interactive"} {
			t.Run(string(protocol)+"/"+source, func(t *testing.T) {
				checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
					checkTVEpisodeUpgrade(t, database, protocol, source)
				})
			})
		}
	}
}

func checkTVEpisodeUpgrade(t *testing.T, database store.DatabaseConfig, protocol model.ReleaseProtocol, source string) {
	ctx := t.Context()
	f := newTVWorkerServices(newTVImportFixture(t, database))
	catalog := f.app.store.Catalog
	setEpisodeUpgradeProfile(f.tvImportFixture, "WEBDL-1080p", 0)
	catalog.Indexer.UpdateOneID(f.indexerID).SetEnableAutoSearch(false).SetEnableInteractiveSearch(false).ExecX(ctx)
	var stage atomic.Int32
	var searches atomic.Int32
	releaseTitle := func(n int32) string {
		return []string{tvUpgradeBaseline, tvImportRelease + "-QUAY", tvImportRelease + "-FERRY"}[n]
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Query().Get("t") == "caps":
			fmt.Fprint(w, `<caps><limits max="100"/><searching><search available="yes" supportedParams="q"/><tv-search available="yes" supportedParams="q,tvdbid,season,ep"/></searching><categories><category id="5000" name="TV"/></categories></caps>`)
		case r.URL.Path == "/nzb":
			fmt.Fprint(w, `<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file><segments><segment>synthetic</segment></segments></file></nzb>`)
		case strings.HasPrefix(r.URL.Path, "/torrent/"):
			step, _ := strconv.Atoi(filepath.Base(r.URL.Path))
			file := releaseTitle(int32(step)) + ".mkv"
			fmt.Fprintf(w, "d4:infod6:lengthi13e4:name%d:%s12:piece lengthi16384e6:pieces20:01234567890123456789ee", len(file), file)
		default:
			if r.URL.Query().Get("t") == "tvsearch" || r.URL.Query().Get("q") != "" {
				searches.Add(1)
			}
			n := stage.Load()
			link, media := "/nzb?id="+strconv.Itoa(int(n)), "application/x-nzb"
			if protocol == model.ProtocolTorrent {
				link, media = "/torrent/"+strconv.Itoa(int(n)), "application/x-bittorrent"
			}
			fmt.Fprintf(w, `<rss version="2.0"><channel><item><guid>episode-%d</guid><title>%s</title><enclosure url="%s" type="%s" length="1500000000"/><attr name="category" value="5000"/><attr name="seeders" value="7"/><attr name="minimumratio" value="2.5"/><attr name="minimumseedtime" value="123"/><attr name="private" value="1"/></item></channel></rss>`, n, releaseTitle(n), link, media)
		}
	}))
	t.Cleanup(server.Close)
	driver := gen.IndexerDriverNewznab
	if protocol == model.ProtocolTorrent {
		driver = gen.IndexerDriverTorznab
	}
	config := gen.IndexerCreate{Name: "Episode upgrades", Driver: driver, BaseUrl: server.URL,
		ApiKey: nullable.NewNullableWithValue(syntheticIndexerKey)}
	config.EnableRss = ptr(true)
	index, _, err := f.app.CreateIndexer(ctx, config)
	f.must(err)
	id := index.Id.String()
	var fake *qbtest.Server
	if protocol == model.ProtocolTorrent {
		fake = qbtest.New(f.app.downloadDir, qbittorrent.Cookie)
		t.Cleanup(fake.Close)
		configureFakeTorrent(t, f.app, fake)
	}

	runJob := func(action string) {
		runTVAutomationJob(f, queuedTVAutomationJob(f, workflow.Args{}.Kind(), action), &worker{app: f.app})
	}
	install := func(title, content string) (*ent.Download, string) {
		t.Helper()
		runJob(workflow.TVSubmitAction)
		name := title + ".mkv"
		var file string
		if fake != nil {
			dir := filepath.Join(f.app.downloadDir, qbittorrent.Category, f.row.ID)
			f.must(os.MkdirAll(dir, 0700))
			file = filepath.Join(dir, name)
			f.must(os.WriteFile(file, []byte(content), 0600))
			fake.SetContentPath(dir)
			fake.SetState("uploading", 1, 0)
		} else {
			f.finish(name)
			file = filepath.Join(f.storage(), name)
			f.must(os.WriteFile(file, []byte(content), 0600))
		}
		runJob(workflow.TVObserveAction)
		runJob(workflow.TVImportAction)
		return f.want(download.PhaseImported, "library_file_recorded"), file
	}

	now := time.Now().UTC()
	key := strings.Repeat("a", 64)
	link := server.URL + "/nzb?id=0"
	if fake != nil {
		link = server.URL + "/torrent/0"
	}
	first := tv.NewCandidate(managed.ManagedResultID(id, key), id, acquisition.Release{
		Key: key, Title: tvUpgradeBaseline, Size: 1_500_000_000, Protocol: protocol, Download: link, PublishedAt: now,
		Attributes: map[string]string{"seeders": "7", "minimumratio": "2.5", "minimumseedtime": "123", "private": "1"},
	}, pendinggrab.SourceAutomatic, now)
	f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
		res, err := f.app.tvSearch().AutograbEpisode(ctx, tx, f.slot.ID, grabdecision.SourceAutomatic, []tv.Candidate{first}, now)
		if err == nil && len(res.Grabbed) == 1 {
			f.row = res.Grabbed[0]
		}
		return err
	}))
	if f.row == nil {
		t.Fatalf("720p grab missing: %v", catalog.GrabDecision.Query().AllX(ctx))
	}
	old, oldSource := install(tvUpgradeBaseline, upgradeOldContent)
	runJob(importing.RetireCleanAction)
	bin := f.setRecycleBin()
	page, err := f.app.wantedQueries(catalog).CutoffUnmet(ctx, wanted.Filter{MediaKind: "tv"})
	f.must(err)
	if len(page.Items) != 1 || page.Items[0].ItemSlotID != f.slot.ID || !slices.Equal(page.Items[0].Reasons, []wanted.Reason{wanted.CutoffUnmet}) {
		t.Fatalf("covered 720p wanted page = %+v", page)
	}

	runBacklog := func() int {
		t.Helper()
		rule := catalog.BacklogRule.Query().OnlyX(ctx)
		var n int
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			var err error
			n, err = f.app.managed.RunBacklogRule(ctx, tx, rule.ID)
			return err
		}))
		return n
	}
	poll := func() {
		t.Helper()
		scheduleID := managed.RSSScheduleKey(id)
		now := time.Now()
		catalog.Schedule.Update().Where(schedule.IDNEQ(scheduleID)).SetNextRunAtMs(now.Add(time.Hour).UnixMilli()).ExecX(ctx)
		catalog.Schedule.UpdateOneID(scheduleID).SetNextRunAtMs(now.Add(-time.Minute).UnixMilli()).ExecX(ctx)
		_, err := f.app.schedules().Dispatch(ctx)
		f.must(err)
		runTVAutomationJob(f, queuedTVAutomationJob(f, managed.IndexerRSSArgs{}.Kind(), ""), f.app.managed.RSSWorker())
		runTVAutomationJob(f, queuedTVAutomationJob(f, managed.IndexerEvaluateArgs{}.Kind(), ""), f.app.managed.EvaluateWorker(f.app.movieSearch().PrepareFeed, f.app.tvSearch().PrepareFeed))
	}

	user := httpapi.WithPrincipal(ctx, access.Principal{UserID: "fixture-owner", Grants: []string{"*"}, CredentialKind: access.CredentialSession})
	queueInteractive := func(tx *store.Tx) (string, error) {
		slot, err := f.app.tvSearch().EpisodeSearchSlot(user, tx.Catalog, strconv.FormatInt(f.series, 10), strconv.FormatInt(f.slot.ItemID, 10))
		if err != nil {
			return "", err
		}
		return f.app.tvSearch().CreateEpisodeSearch(user, tx, slot, "")
	}
	stage.Store(1)
	f.row = nil
	var interactiveSearch *ent.TVSearch
	var interactiveRelease string
	switch source {
	case "rss":
		poll()
	case "interactive":
		var searchID string
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			var err error
			searchID, err = queueInteractive(tx)
			return err
		}))
		runJob(workflow.TVSearchAction)
		search, err := tv.LoadSearch(ctx, catalog, searchID)
		f.must(err)
		releases, err := f.app.tvSearch().ReadEpisodeSearchResults(ctx, search, id)
		f.must(err)
		if len(releases) != 1 || !releases[0].Accepted {
			t.Fatalf("interactive below-cutoff results = %+v", releases)
		}
		interactiveSearch, interactiveRelease = search, releases[0].ID
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			_, err := f.app.tvSearch().GrabRelease(user, tx, search, interactiveRelease, "fixture-owner")
			return err
		}))
	default:
		if got := runBacklog(); got != 1 {
			t.Fatalf("backlog enqueued %d upgrade searches", got)
		}
		budgets, err := f.app.managed.SearchBudgets(ctx)
		f.must(err)
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			_, err := f.app.managed.DispatchSearchQueue(ctx, tx, budgets)
			return err
		}))
		runJob(workflow.TVSearchAction)
		if searches.Load() == 0 {
			t.Fatal("backlog search never reached the tracker")
		}
	}
	f.row, err = catalog.Download.Query().Where(download.IDNEQ(old.ID)).Only(ctx)
	if err != nil {
		t.Fatalf("1080p grab: %v, decisions %v", err, catalog.GrabDecision.Query().AllX(ctx))
	}
	upgraded, _ := install(releaseTitle(1), tvImportContent)
	runJob(importing.RetireCleanAction)
	recycled := filepath.Join(bin, f.place.RootFolderID, filepath.FromSlash(old.LibraryPath))
	if data, err := os.ReadFile(recycled); err != nil || string(data) != upgradeOldContent {
		t.Errorf("recycled file %s: %q, %v", recycled, data, err)
	}
	if data, err := os.ReadFile(f.destination(upgraded)); err != nil || string(data) != tvImportContent {
		t.Errorf("replacement: %q, %v", data, err)
	}
	if got := notificationsOf(t, catalog, contract.FileUpgraded); len(got) != 1 {
		t.Errorf("upgrade notifications: %v", got)
	}
	if got := notificationsOf(t, catalog, contract.FileImported); len(got) != 1 {
		t.Errorf("file import notifications: %v", got)
	}
	f.wantSlot("complete", 1)
	if fake != nil {
		if data, err := os.ReadFile(oldSource); err != nil || string(data) != upgradeOldContent {
			t.Errorf("seeding source: %q, %v", data, err)
		}
		prior := catalog.Download.GetX(ctx, old.ID)
		if prior.Retention != download.RetentionSeeding || prior.SeedObligation == nil ||
			prior.SeedObligation.MinRatio != 2.5 || prior.Phase != download.PhaseImported {
			t.Errorf("old seed obligation: %+v", prior)
		}
		if _, _, n := fake.Counts(); n != 0 {
			t.Errorf("torrent client received %d delete requests", n)
		}
	}

	page, err = f.app.wantedQueries(catalog).CutoffUnmet(ctx, wanted.Filter{MediaKind: "tv"})
	f.must(err)
	if len(page.Items) != 0 || runBacklog() != 0 {
		t.Fatalf("completed cutoff still wanted: %+v", page)
	}
	stage.Store(2)
	if source == "rss" {
		poll()
		decision := catalog.GrabDecision.Query().Where(grabdecision.TitleEQ(releaseTitle(2))).OnlyX(ctx)
		if decision.Verdict != grabdecision.VerdictRejected || !slices.Contains(decision.Codes, string(evaluate.CutoffMet)) {
			t.Errorf("post-cutoff RSS verdict: %+v", decision)
		}
	}
	if n := catalog.Download.Query().CountX(ctx); n != 2 {
		t.Errorf("post-cutoff downloads = %d", n)
	}
	f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
		if _, err := queueInteractive(tx); err == nil {
			t.Error("interactive search was admitted after cutoff")
		}
		if interactiveSearch != nil {
			if _, err := f.app.tvSearch().GrabRelease(user, tx, interactiveSearch, interactiveRelease, "fixture-owner"); err == nil {
				t.Error("a cached release bypassed the current cutoff")
			}
		}
		return nil
	}))
}

func tvUpgradeOffer(f *tvWorkerFixture, source pendinggrab.Source, title string, now time.Time) tv.Candidate {
	sum := sha256.Sum256([]byte(title))
	key := hex.EncodeToString(sum[:])
	return tv.NewCandidate(managed.ManagedResultID(f.indexerID, key), f.indexerID, acquisition.Release{
		Key: key, Title: title, Size: 1_500_000_000, Download: f.indexerURL + "/api?t=get&id=" + key, PublishedAt: now,
	}, source, now)
}

func offerEpisodeUpgrade(f *tvWorkerFixture, ctx context.Context, source grabdecision.Source, now time.Time, offers ...tv.Candidate) (tv.AutograbResult, error) {
	var res tv.AutograbResult
	err := f.app.store.Transact(ctx, func(tx *store.Tx) error {
		var err error
		res, err = f.app.tvSearch().AutograbEpisode(ctx, tx, f.slot.ID, source, offers, now)
		return err
	})
	return res, err
}

func wantTVUpgradeRejection(f *tvWorkerFixture, candidate tv.Candidate, code evaluate.Code) {
	f.Helper()
	decision := f.app.store.Catalog.GrabDecision.Query().Where(grabdecision.ReleaseKeyEQ(candidate.Key)).
		Order(grabdecision.ByID()).AllX(f.Context())
	if len(decision) == 0 {
		f.Fatalf("no decision for %s", candidate.Release.Title)
	}
	last := decision[len(decision)-1]
	if last.Verdict != grabdecision.VerdictRejected || !slices.Contains(last.Codes, string(code)) {
		f.Errorf("wanted %s for %s, got %s %v", code, candidate.Release.Title, last.Verdict, last.Codes)
	}
}

func TestTVEpisodeUpgradePropers(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f := newTVWorkerServices(newTVImportFixture(t, database))
		ctx, catalog := t.Context(), f.app.store.Catalog
		setEpisodeUpgradeProfile(f.tvImportFixture, "WEBDL-1080p", 0)
		file := f.seedEpisodeFile("Season 1/"+tvUpgradeBaseline+".mkv", "WEBDL-720p")
		now := catalog.CatalogFile.GetX(ctx, file.ID).CreatedAt
		settings := catalog.MediaSettings.Create().SetMediaKind(mediasettings.MediaKindTv).SaveX(ctx)
		proper := tvUpgradeOffer(f, pendinggrab.SourceRss, "Harbor.Signal.S01E02.720p.PROPER.WEB-DL-FERRY", now)
		repack := tvUpgradeOffer(f, pendinggrab.SourceRss, "Harbor.Signal.S01E02.720p.REPACK.WEB-DL-FERRY", now)
		for _, tc := range []struct {
			age    time.Duration
			policy mediasettings.PropersRepacks
			offer  tv.Candidate
			code   evaluate.Code
		}{
			{8 * 24 * time.Hour, mediasettings.PropersRepacksPreferAndUpgrade, proper, evaluate.ProperForOldFile},
			{7 * 24 * time.Hour, mediasettings.PropersRepacksDoNotUpgrade, proper, evaluate.PropersDisabled},
			{7 * 24 * time.Hour, mediasettings.PropersRepacksDoNotPrefer, proper, evaluate.CustomFormatScore},
			{7 * 24 * time.Hour, mediasettings.PropersRepacksPreferAndUpgrade, repack, evaluate.RepackGroupMismatch},
		} {
			catalog.MediaSettings.UpdateOneID(settings.ID).SetPropersRepacks(tc.policy).ExecX(ctx)
			res, err := offerEpisodeUpgrade(f, ctx, grabdecision.SourceRss, now.Add(tc.age), tc.offer)
			f.must(err)
			if len(res.Grabbed) != 0 {
				t.Fatalf("%s policy/age %s unexpectedly grabbed: %+v", tc.policy, tc.age, res)
			}
			wantTVUpgradeRejection(f, tc.offer, tc.code)
		}
		// Exactly seven days is still within the RSS proper window.
		res, err := offerEpisodeUpgrade(f, ctx, grabdecision.SourceRss, now.Add(7*24*time.Hour), proper)
		f.must(err)
		if len(res.Grabbed) != 1 {
			t.Fatalf("fresh proper was refused: %+v; %v", res, catalog.GrabDecision.Query().AllX(ctx))
		}
	})
}

func TestTVEpisodeUpgradeFormat(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f := newTVWorkerServices(newTVImportFixture(t, database))
		ctx, now, catalog := t.Context(), time.Now(), f.app.store.Catalog
		user := httpapi.WithPrincipal(ctx, access.Principal{UserID: "fixture-owner", Grants: []string{"*"}, CredentialKind: access.CredentialSession})
		format, err := f.app.CreateCustomFormat(user, gen.CustomFormatInput{Name: "Preferred encode", Conditions: []gen.CustomFormatCondition{
			{Name: "x265", Type: gen.CustomFormatConditionTypeReleaseTitle, Required: true, Patterns: &[]string{`\bx265\b`}},
			{Name: "French audio", Type: gen.CustomFormatConditionTypeLanguage, Required: true, Values: &[]string{"fr"}},
		}})
		f.must(err)
		setEpisodeUpgradeProfile(f.tvImportFixture, "WEBDL-720p", 10)
		catalog.ProfileScore.Create().SetQualityProfileID(f.place.QualityProfileID).SetCustomFormatID(format.Id).SetDomain("tv").SetScore(10).ExecX(ctx)
		f.seedEpisodeFile("Season 1/"+tvUpgradeBaseline+".mkv", "WEBDL-720p")
		query := f.app.wantedQueries(catalog)
		set, err := backlog.Candidates(ctx, f.app.releaseParser, catalog, query, backlog.Rule{MediaKind: "tv",
			Reasons: []string{string(wanted.FormatBelowCutoff)}, PostReleaseGrace: 6 * time.Hour, CycleStartedAt: now}, now)
		f.must(err)
		if len(set.Candidates) != 1 || set.Candidates[0].Score == nil || *set.Candidates[0].Score != 0 ||
			!slices.Equal(set.Candidates[0].Reasons, []wanted.Reason{wanted.FormatBelowCutoff}) {
			t.Fatalf("CF backlog: %+v", set)
		}
		candidate := tvUpgradeOffer(f, pendinggrab.SourceAutomatic, "Harbor.Signal.S01E02.720p.WEB-DL.x265-QUAY", now)
		candidate.Release.Attributes = map[string]string{"language": "fra"}
		res, err := offerEpisodeUpgrade(f, ctx, grabdecision.SourceAutomatic, now, candidate)
		f.must(err)
		if len(res.Grabbed) != 1 {
			t.Fatalf("CF upgrade did not grab: %v", catalog.GrabDecision.Query().AllX(ctx))
		}
		f.row = res.Grabbed[0]
		f.run(workflow.TVSubmitAction)
		f.finish(candidate.Release.Title + ".mkv")
		f.run(workflow.TVObserveAction)
		f.run(workflow.TVImportAction)
		f.want(download.PhaseImported, "library_file_recorded")
		page, err := f.app.wantedQueries(catalog).CutoffUnmet(ctx, wanted.Filter{MediaKind: "tv"})
		f.must(err)
		if len(page.Items) != 0 {
			t.Fatalf("CF cutoff still wanted: %+v", page)
		}
	})
}

func TestTVEpisodeUpgradeRevalidatesHoldsAndRaces(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f := newTVWorkerServices(newTVImportFixture(t, database))
		ctx, now, catalog := t.Context(), time.Now().UTC(), f.app.store.Catalog
		setEpisodeUpgradeProfile(f.tvImportFixture, "WEBDL-1080p", 0)
		f.seedEpisodeFile("Season 1/"+tvUpgradeBaseline+".mkv", "WEBDL-720p")
		for _, tc := range []struct {
			title string
			code  evaluate.Code
		}{
			{"Harbor.Signal.S01E02.720p.WEB-DL-SHIP", evaluate.CustomFormatScore},
			{"Harbor.Signal.S01E02.480p.WEB-DL-SHIP", evaluate.BetterQuality},
		} {
			offer := tvUpgradeOffer(f, pendinggrab.SourceAutomatic, tc.title, now)
			res, err := offerEpisodeUpgrade(f, ctx, grabdecision.SourceAutomatic, now, offer)
			f.must(err)
			if len(res.Grabbed) != 0 {
				t.Fatalf("grabbed %s with an incumbent", tc.title)
			}
			wantTVUpgradeRejection(f, offer, tc.code)
		}

		// A higher quality than the first file cannot displace a second
		// file whose cutoff is already satisfied.
		met := f.seedEpisodeFile("Season 1/"+tvImportRelease+"-SHIP.mkv", "WEBDL-1080p")
		offer := tvUpgradeOffer(f, pendinggrab.SourceAutomatic, tvImportRelease+"-FERRY", now)
		res, err := offerEpisodeUpgrade(f, ctx, grabdecision.SourceAutomatic, now, offer)
		f.must(err)
		if len(res.Grabbed) != 0 {
			t.Fatal("a candidate beat only one of the files")
		}
		wantTVUpgradeRejection(f, offer, evaluate.CutoffMet)
		catalog.CatalogFile.DeleteOneID(met.ID).ExecX(ctx)
		f.must(os.Remove(filepath.Join(f.library, met.Path)))

		delay, err := f.app.CreateDelayProfile(ctx, gen.DelayProfileInput{Name: "TV upgrade delay", PreferredProtocol: "usenet", UsenetDelaySeconds: 3600})
		f.must(err)
		_, err = f.app.ReplaceTVDelaySlot(ctx, f.place.SlotDefinitionID, gen.DelaySlotInput{DelayProfileId: nullable.NewNullableWithValue(delay.Id)})
		f.must(err)
		a := tvUpgradeOffer(f, pendinggrab.SourceAutomatic, tvImportRelease+"-FERRY", now)
		b := tvUpgradeOffer(f, pendinggrab.SourceAutomatic, tvImportRelease+"-QUAY", now)
		res, err = offerEpisodeUpgrade(f, ctx, grabdecision.SourceAutomatic, now, a)
		f.must(err)
		if len(res.Held) != 1 || len(res.Grabbed) != 0 {
			t.Fatalf("wanted one hold, got %+v", res)
		}
		setEpisodeUpgradeProfile(f.tvImportFixture, "WEBDL-720p", 0)
		res, err = offerEpisodeUpgrade(f, ctx, grabdecision.SourceResolve, now.Add(2*time.Hour))
		f.must(err)
		if len(res.Grabbed) != 0 || catalog.PendingGrab.Query().CountX(ctx) != 0 {
			t.Fatalf("profile change did not clear the hold: %+v", res)
		}
		wantTVUpgradeRejection(f, a, evaluate.CutoffMet)

		setEpisodeUpgradeProfile(f.tvImportFixture, "WEBDL-1080p", 0)
		catalog.ItemSlot.UpdateOneID(f.slot.ID).SetMonitored(false).ExecX(ctx)
		res, err = offerEpisodeUpgrade(f, ctx, grabdecision.SourceAutomatic, now.Add(2*time.Hour), a)
		f.must(err)
		if len(res.Grabbed) != 0 {
			t.Fatalf("grabbed an upgrade for an unmonitored episode: %+v", res)
		}
		catalog.ItemSlot.UpdateOneID(f.slot.ID).SetMonitored(true).ExecX(ctx)
		catalog.Indexer.UpdateOneID(f.indexerID).SetLimits(model.Limits{GrabLimit: 10, GrabWindow: "day", QueryWindow: "day"}).ExecX(ctx)
		goTime := make(chan struct{})
		result := make(chan error, 2)
		for _, offer := range []tv.Candidate{a, b} {
			go func() {
				<-goTime
				_, err := offerEpisodeUpgrade(f, ctx, grabdecision.SourceAutomatic, now.Add(2*time.Hour), offer)
				result <- err
			}()
		}
		close(goTime)
		f.must(<-result)
		f.must(<-result)
		if n := catalog.Download.Query().CountX(ctx); n != 1 {
			t.Fatalf("racing better candidates created %d downloads", n)
		}
	})
}

func TestTVEpisodeUpgradePreservesSharedFile(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f := newTVWorkerFixture(t, database)
		ctx, catalog := t.Context(), f.app.store.Catalog
		setEpisodeUpgradeProfile(f.tvImportFixture, "WEBDL-1080p", 0)
		other := catalog.Item.Create().SetKind(item.KindEpisode).SetTitle("Third").SetCleanTitle("third").SetSortKey(3).
			SetContainerID(f.info.SeasonID).SetCatalogState(item.CatalogStateComplete).SetNillableReleaseAt(catalog.Item.GetX(ctx, f.slot.ItemID).ReleaseAt).SaveX(ctx)
		catalog.EpisodeInfo.Create().SetItem(other).SetSeasonID(f.info.SeasonID).SetSeasonNumber(1).SetEpisodeNumber(3).ExecX(ctx)
		otherSlot := catalog.ItemSlot.Create().SetItemID(other.ID).SetTitleSlotID(f.slot.TitleSlotID).
			SetSlotDefinitionID(f.slot.SlotDefinitionID).SetMonitored(false).SetCoverage(itemslot.CoverageComplete).SaveX(ctx)
		old := f.seedEpisodeFile("Season 1/Harbor.Signal.S01E02E03.720p.WEB-DL-QUAY.mkv", "WEBDL-720p")
		catalog.CatalogFileLink.Create().SetFileID(old.ID).SetItemSlotID(otherSlot.ID).ExecX(ctx)

		now := time.Now()
		candidate := tvUpgradeOffer(f, pendinggrab.SourceRss, tvImportRelease+"-SAND", now)
		res, err := offerEpisodeUpgrade(f, ctx, grabdecision.SourceRss, now, candidate)
		f.must(err)
		if len(res.Grabbed) != 0 {
			t.Fatalf("grabbed part of a shared file: %+v", res)
		}
		wantTVUpgradeRejection(f, candidate, evaluate.SameItems)

		// A file can become shared after the grab was reserved. Import must
		// independently protect the episode that still needs it.
		f.run(workflow.TVSubmitAction)
		f.finish(tvImportFile)
		f.run(workflow.TVObserveAction)
		f.run(workflow.TVImportAction)
		f.want(download.PhaseImported, importing.ImportNotAnUpgrade)
		if data, err := os.ReadFile(filepath.Join(f.library, old.Path)); err != nil || string(data) != upgradeOldContent {
			t.Fatalf("shared file: %q, %v", data, err)
		}
		if n := catalog.CatalogFile.GetX(ctx, old.ID).QueryLinks().CountX(ctx); n != 2 {
			t.Fatalf("shared file only has %d links", n)
		}
	})
}

func TestTVEpisodeUpgradeRefusesLateEqualAndWorse(t *testing.T) {
	for _, tc := range []struct {
		name, incumbent, code string
	}{
		{"equal", tvImportRelease + "-QUAY", "NotCustomFormatUpgrade"},
		{"worse", "Harbor.Signal.S01E02.1080p.BluRay-QUAY", "NotQualityUpgrade"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f := newTVWorkerFixture(t, database)
				ctx, catalog := t.Context(), f.app.store.Catalog
				setEpisodeUpgradeProfile(f.tvImportFixture, "WEBDL-1080p", 0)
				profile := catalog.QualityProfile.GetX(ctx, f.place.QualityProfileID)
				profile.Update().SetItems(append(profile.Items,
					model.QualityProfileItem{Name: "Bluray-1080p", Qualities: []string{"Bluray-1080p"}, Allowed: true})).ExecX(ctx)
				f.run(workflow.TVSubmitAction)
				f.finish(tvImportFile)
				f.run(workflow.TVObserveAction)
				// A better or equal file appears after the grab was accepted.
				old := f.seedEpisodeFile("Season 1/"+tc.incumbent+".mkv", "")
				f.run(workflow.TVImportAction)
				f.want(download.PhaseImported, importing.ImportNotAnUpgrade)
				if got := notificationsOf(t, catalog, contract.ImportRejected); len(got) != 1 {
					t.Fatalf("import rejection notifications = %v", got)
				} else if reasons := got[0]["rejections"].([]any); len(reasons) != 1 || reasons[0].(map[string]any)["code"] != tc.code {
					t.Errorf("import rejection = %v, want %s", reasons, tc.code)
				}
				if content, err := os.ReadFile(filepath.Join(f.library, old.Path)); err != nil || string(content) != upgradeOldContent {
					t.Errorf("current file after refused import = %q, %v", content, err)
				}
				f.wantSlot(itemslot.CoverageComplete, 1)
			})
		})
	}
}

// Exercise a lost worker process with a published replacement and a retire
// set on disk. River must replay Record and Clean using just the journal.
func TestHardRestartAfterTVUpgradePublication(t *testing.T) {
	h := newTVRestart(t, true)
	episode := h.prepareEpisode(false)
	h.shutdown()
	bin := filepath.Join(h.root, "recycle")
	h.must(os.Mkdir(bin, 0700))
	var prior *ent.CatalogFile
	h.inspect(func(catalog *ent.Client) {
		slot := catalog.ItemSlot.Query().OnlyX(h.ctx)
		placement := catalog.TitleSlot.GetX(h.ctx, slot.TitleSlotID)
		profile := catalog.QualityProfile.GetX(h.ctx, placement.QualityProfileID)
		profile.Update().SetItems([]model.QualityProfileItem{
			{Name: "WEBDL-720p", Qualities: []string{"WEBDL-720p"}, Allowed: true},
			{Name: "WEBDL-1080p", Qualities: []string{"WEBDL-1080p"}, Allowed: true},
		}).SetCutoff("WEBDL-1080p").SetUpgradesAllowed(true).ExecX(h.ctx)
		rel := filepath.Join(placement.Path, "Seeded episode 720p WEB-DL.mkv")
		full := filepath.Join(h.config.TVLibraryDir, rel)
		h.must(os.MkdirAll(filepath.Dir(full), 0700))
		h.must(os.WriteFile(full, []byte(upgradeOldContent), 0600))
		prior = catalog.CatalogFile.Create().SetPath(filepath.ToSlash(rel)).SetSizeBytes(int64(len(upgradeOldContent))).
			SetTitleSlotID(placement.ID).SetRootFolderID(placement.RootFolderID).SetQuality("WEBDL-720p").SaveX(h.ctx)
		catalog.CatalogFileLink.Create().SetFileID(prior.ID).SetItemSlotID(slot.ID).ExecX(h.ctx)
		slot.Update().SetCoverage(itemslot.CoverageComplete).ExecX(h.ctx)
		catalog.RecycleBinSettings.Create().SetID(importing.GlobalRecycleBin).SetPath(bin).ExecX(h.ctx)
	})
	h.launch(true)
	h.grabEpisode(episode)
	h.waitKilled()
	var interrupted *ent.Download
	h.inspectStore(func(db *store.Store) {
		interrupted = db.Catalog.Download.GetX(h.ctx, h.id)
		target := db.Catalog.DownloadTarget.Query().OnlyX(h.ctx)
		if interrupted.Phase != download.PhaseImporting || len(target.Retire) != 1 || target.Retire[0].FileID != prior.ID {
			t.Fatalf("interrupted upgrade: %s; journal %+v", interrupted.Phase, target.Retire)
		}
		h.abandoned(db, workflow.TVImportAction)
	})
	h.checkPayload(interrupted)
	if _, err := os.Stat(filepath.Join(h.config.TVLibraryDir, prior.Path)); !os.IsNotExist(err) {
		t.Fatalf("old file was not retired before publication: %v", err)
	}
	h.launch(false)
	h.waitPhase(download.PhaseImported)
	recycled := filepath.Join(bin, prior.RootFolderID, filepath.FromSlash(prior.Path))
	waitUntil(t, h.ctx, func() bool {
		data, err := os.ReadFile(recycled)
		return err == nil && string(data) == upgradeOldContent
	})
	h.shutdown()
	h.checkImported(&interrupted.LibraryPath)
	h.checkJobAttemptsAndSubmission(map[string]int{workflow.TVSubmitAction: 1, workflow.TVImportAction: 2, importing.RetireCleanAction: 1})
}
