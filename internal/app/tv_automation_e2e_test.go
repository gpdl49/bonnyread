package app

import (
	"bytes"
	"context"
	"encoding/json"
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

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/rtorrent/rtorrenttest"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/pcdtest"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexerdiscoveredrelease"
)

// TestTVAutomationE111 exercises D38 through HTTP and the composed scheduler,
// River workers and restart lifecycle. E1.11's monitoring is verified in Wanted,
// grabbing at the client and in activity, and importing in episode coverage,
// the renamed library file and a media server refresh. A later RSS poll proves
// automatic upgrade, retirement and torrent retention. The first and last
// polls prove release matching and the cutoff, respectively. The pack follows
// the same path through acquisition and upgrade, with one notification each.
func TestTVAutomationE111(t *testing.T) {
	tracker := newE111Tracker(t)
	profileRepo := pcdtest.NewRepo(t)
	profileRepo.Commit("v2", map[string]string{
		"pcd.json": pcdtest.Manifest(pcdtest.Schema(t), "1.1.0"),
		"ops/0.base.sql": `
INSERT INTO quality_profiles (name, upgrades_allowed, upgrade_score_increment) VALUES ('TV automation', 1, 1);
INSERT INTO quality_profile_qualities (quality_profile_name, quality_name, position, enabled, upgrade_until) VALUES
  ('TV automation', 'HDTV-720p', 3, 1, 0),
  ('TV automation', 'HDTV-1080p', 2, 1, 0),
  ('TV automation', 'WEBDL-1080p', 1, 1, 1),
  ('TV automation', 'Bluray-1080p', 0, 1, 0);
`,
	})
	for _, scenario := range []e111Scenario{
		{name: "standard-usenet"},
		{name: "daily-usenet", daily: true},
		{name: "standard-public-torrent", torrent: true},
		{name: "daily-public-torrent", daily: true, torrent: true},
		{name: "standard-usenet-pack", pack: true},
		{name: "standard-public-torrent-pack", pack: true, torrent: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				checkE111(t, database, scenario, tracker, profileRepo.URL())
			})
		})
	}
}

type e111Scenario struct {
	name                 string
	daily, torrent, pack bool
}

type e111Offer struct {
	id, title string
}

func (s e111Scenario) offer(id, quality string) e111Offer {
	episode := "S01E01"
	switch {
	case s.daily:
		episode = "2021.01.03"
	case s.pack:
		episode = "S01"
	}
	return e111Offer{id, "Quiet.Harbor." + episode + "." + quality + ".H264-Test"}
}

type e111Run struct {
	*testing.T
	*identityHarness
	owner   credential
	key     string
	running bool
}

func checkE111(t *testing.T, database store.DatabaseConfig, scenario e111Scenario, tracker e111Tracker, profileURL string) {
	indexer := &e111Indexer{t: t, record: tracker.record, torrent: scenario.torrent, pack: scenario.pack}
	indexerURL := e111Server(t, indexer.serve)
	metadata := e111Server(t, func(w http.ResponseWriter, r *http.Request) {
		if scenario.pack && r.URL.Path == "/v4/series/101/episodes/default" {
			third := ""
			if scenario.torrent {
				third = `,{"id":303,"seriesId":101,"name":"Third","seasonNumber":1,"number":3,"aired":"2021-01-17","runtime":42}`
			}
			fmt.Fprintf(w, `{"status":"success","data":{"series":{"id":101},"episodes":[
				{"id":301,"seriesId":101,"name":"Pilot","seasonNumber":1,"number":1,"aired":"2021-01-03","runtime":42},
				{"id":302,"seriesId":101,"name":"Second","seasonNumber":1,"number":2,"aired":"2021-01-10","runtime":42}%s]}}`, third)
			return
		}
		(&tvFlowServices{}).serveTVDB(w, r)
	})
	nzb := &e111NZBFast{t: t}
	h := openIdentityApp(t, func(config *Config) {
		config.Database = database
		config.TVLibraryDir = filepath.Join(filepath.Dir(config.LibraryDir), "television")
		if err := os.Mkdir(config.TVLibraryDir, 0700); err != nil {
			t.Fatal(err)
		}
		config.TVDBOrigin, config.TMDbOrigin = metadata, metadata
		nzb.root = config.DownloadDir
		if !scenario.torrent {
			config.NZBFastOrigin = e111Server(t, nzb.serve)
		}
	})
	h.rotatePeers = true
	run := &e111Run{T: t, identityHarness: h, owner: cookieCredential(h.login())}
	bin := filepath.Join(filepath.Dir(h.config.LibraryDir), "recycle")
	run.must("create recycle directory", os.Mkdir(bin, 0700))
	run.call("configure recycle bin", "PUT", "/api/v1/recycle-bin", fmt.Sprintf(`{"path":%q,"retentionDays":7,"roots":[]}`, bin), 200)
	run.call("configure TVDB", "PUT", "/api/v1/metadata/credentials/tvdb/api-key", `{"secret":"synthetic-tvdb-key"}`, 200)

	var torrent *rtorrenttest.Server
	if scenario.torrent {
		torrent = rtorrenttest.New(h.config.DownloadDir)
		t.Cleanup(torrent.Close)
		seeding := defaultSeedingSettings()
		seeding.SeedMode, seeding.SeedRatio, seeding.SeedSeconds = gen.RatioOrTime, 1, 0
		seeding.Removal, seeding.SeedPollSeconds = gen.TorrentSeedingSettingsRemovalRemoveData, 1
		if scenario.pack {
			seeding.RemoveLinkedData = true
		}
		input, err := json.Marshal((rtorrentFake{torrent}).input(&seeding))
		run.must("encode torrent settings", err)
		run.call("configure torrent client", "PUT", "/api/v1/settings/download-client", string(input), 200)
	}
	refreshes, notices := run.notifications(scenario.pack)
	t.Cleanup(run.stop)
	if scenario.torrent {
		tracker.install(run)
	} else {
		run.start()
	}
	run.call("link synthetic TV profile database", "POST", "/api/v1/profile-databases",
		fmt.Sprintf(`{"name":"Automation","shortName":"automation","repoUrl":%q,"branch":"v2"}`, profileURL), 201)
	var profile gen.QualityProfile
	run.wait("materialize TV upgrade profile", func() bool {
		profiles := decode[gen.QualityProfiles](t, run.call("read TV quality profiles", "GET", "/api/v1/quality-profiles?mediaKind=tv", "", 200))
		for _, candidate := range profiles.Items {
			if candidate.Name == "automation/TV automation" {
				profile = candidate
				return true
			}
		}
		return false
	})
	if !profile.UpgradesAllowed || profile.Cutoff != "WEBDL-1080p" {
		t.Fatalf("materialize TV upgrade profile: %+v", profile)
	}
	slots := decode[gen.TVSlotProfiles](t, run.call("find TV slot", "GET", "/api/v1/tv-slot-profiles", "", 200))
	if len(slots.Items) != 1 {
		t.Fatalf("configure profile: expected one TV slot, got %+v", slots.Items)
	}
	run.call("link TV profile", "PUT", "/api/v1/tv-slot-profiles/"+slots.Items[0].SlotDefinitionId,
		fmt.Sprintf(`{"profileId":%d}`, profile.Id), 200)

	series := decode[gen.TVSeries](t, run.call("add series from TVDB", "POST", "/api/v1/tv/series", `{"metadataId":"tvdb:101"}`, 200))
	seriesPath := "/api/v1/tv/series/" + series.Id
	if scenario.daily {
		run.call("select daily series", "PUT", seriesPath+"/series-type", `{"seriesType":"daily"}`, 200)
	}
	episodes := func() []gen.TVEpisode {
		return decode[gen.TVSeriesDetails](t, run.call("read episode coverage", "GET", seriesPath, "", 200)).Seasons[0].Episodes
	}
	for _, episode := range episodes() {
		run.call("monitor episode", "PUT", seriesPath+"/episodes/"+episode.Id+"/monitoring", `{"monitored":true}`, 200)
	}
	wantEpisodes := 1
	if scenario.pack {
		wantEpisodes = 2
	}
	wanted := func() int {
		return len(decode[gen.TVWantedPage](t, run.call("read wanted episodes", "GET", "/api/v1/tv/wanted", "", 200)).Items)
	}
	var cutoffFile, improvableFile *ent.CatalogFile
	wantMissing := wantEpisodes
	if scenario.torrent && scenario.pack {
		placement := run.core.store.Catalog.TitleSlot.Query().OnlyX(t.Context())
		placement.Update().SetPackPolicyOverride(map[string]any{"policy": "any"}).ExecX(t.Context())
		for _, ep := range episodes() {
			if ep.Number == 1 {
				continue
			}
			quality := "720p.HDTV"
			if ep.Number == 3 {
				quality = "1080p.WEB-DL"
			}
			relative := filepath.Join(placement.Path, fmt.Sprintf("Quiet.Harbor.S01E%02d.%s-Test.mkv", ep.Number, quality))
			run.write(filepath.Join(h.config.TVLibraryDir, relative), e111Payload("incumbent"))
			episodeID, err := strconv.ParseInt(ep.Id, 10, 64)
			run.must("parse incumbent episode", err)
			var file *ent.CatalogFile
			run.must("record existing episode", run.core.store.Transact(t.Context(), func(tx *store.Tx) error {
				file, err = tvcatalog.RecordTVFileInPlace(t.Context(), tx, tvcatalog.TVFileInput{
					RootID: placement.RootFolderID, Path: relative, SizeBytes: int64(len(e111Payload("incumbent"))), TitleSlotID: placement.ID,
					EpisodeIDs: []int64{episodeID}, Source: catalogfile.SourceRescan,
				})
				return err
			}))
			if ep.Number == 3 {
				cutoffFile = file
			} else {
				improvableFile = file
			}
		}
		wantMissing = 1
	}
	if got := wanted(); got != wantMissing {
		t.Fatalf("monitoring / wanted query: got %d wanted episodes, want %d", got, wantMissing)
	}

	config := fmt.Sprintf(`{"name":"Fixture Newznab","driver":"newznab","baseUrl":%q,"apiKey":%q,"enableRss":true,
		"enableAutoSearch":false,"movieCategories":[]}`, indexerURL, syntheticIndexerKey)
	if scenario.torrent {
		config = fmt.Sprintf(`{"name":"Fixture public tracker","driver":"cardigann","definitionId":"internetarchive",
			"baseUrl":%q,"enableRss":true,"enableAutoSearch":false,"movieCategories":[]}`, indexerURL)
	}
	id := decode[gen.Indexer](t, run.call("configure RSS indexer", "POST", "/api/v1/indexers", config, 201)).Id
	run.key = managed.RSSScheduleKey(id.String())

	submissions := func() int {
		if torrent != nil {
			return torrent.Counts().Loads
		}
		return nzb.count()
	}
	downloadIDs := func() []string {
		var ids []string
		if scenario.pack {
			reservations := decode[gen.TVPackReservationPage](t, run.call("read pack activity", "GET", "/api/v1/tv/pack-reservations", "", 200))
			for _, reservation := range reservations.Items {
				if !reservation.FullSeason {
					t.Fatal("season pack / expected a full-season reservation")
				}
				ids = append(ids, reservation.Id.String())
			}
		} else {
			activity := decode[gen.TVDownloads](t, run.call("read TV activity", "GET", "/api/v1/tv/downloads", "", 200))
			for _, row := range activity.Items {
				ids = append(ids, row.Id.String())
			}
		}
		return ids
	}

	first := scenario.offer("first", "1080p.HDTV")
	wrongSeries := e111Offer{"wrong-series", strings.Replace(first.title, "Quiet.Harbor", "Other.Series", 1)}
	negative := []e111Offer{wrongSeries}
	if scenario.daily {
		negative = append(negative, e111Offer{"wrong-date", strings.Replace(first.title, "2021.01.03", "2021.01.04", 1)})
	}
	run.poll(indexer, "reject unrelated releases", negative...)
	if len(downloadIDs()) != 0 || submissions() != 0 {
		t.Fatal("release matching: wrong series or air date was grabbed")
	}

	type imported struct {
		row     *ent.Download
		files   []*ent.CatalogFile
		sources []string
	}
	acquire := func(step string, offer e111Offer, count int) imported {
		t.Helper()
		loseAdd := scenario.torrent && scenario.pack && count == 1
		if loseAdd {
			torrent.LoseLoadResponse()
		}
		run.poll(indexer, step, offer)
		readDownloads := func() *ent.Download {
			ids := downloadIDs()
			if len(ids) != count {
				return nil
			}
			for _, id := range ids {
				row := run.core.store.Catalog.Download.GetX(t.Context(), id)
				if row.ReleaseTitle == offer.title {
					return row
				}
			}
			return nil
		}
		if loseAdd {
			run.wait("lost torrent add response is durable", func() bool {
				row := readDownloads()
				return row != nil && row.Phase == download.PhaseSubmissionUnknown && row.AddIntent && row.ClientID == "" && submissions() == 1
			})
			pending := readDownloads()
			hash, err := downloads.TorrentAddIdentity(t.Context(), run.core.store.Catalog, pending.ID)
			run.must("read captured torrent hash", err)
			if hash == "" || !torrent.Present(hash) {
				t.Fatal("the client accepted the captured torrent before dropping the response")
			}
			run.restart()
			torrent.Recover()
		}
		var row *ent.Download
		run.wait(step+" / automatic grab and client submission", func() bool {
			row = readDownloads()
			return row != nil && row.ClientID != "" && row.Phase == download.PhaseDownloading && submissions() == count
		})
		downloadID, clientID := row.ID, row.ClientID
		run.restart()
		after := readDownloads()
		if after == nil || after.ID != downloadID || after.ClientID != clientID || submissions() != count {
			t.Fatalf("%s / restart: lost download %s or repeated the add", step, downloadID)
		}
		var sources []string
		payload := e111Payload(offer.id)
		if torrent != nil {
			dir, ok := torrent.Get(clientID, "d.directory_base").(string)
			if !ok || filepath.Base(dir) != downloadID {
				t.Fatalf("%s / torrent save directory: %q", step, dir)
			}
			name := offer.title + ".mkv"
			if scenario.pack {
				name = offer.title
				for ep := 1; ep <= len(episodes()); ep++ {
					file := strings.Replace(offer.title, ".S01.", fmt.Sprintf(".S01E%02d.", ep), 1) + ".mkv"
					sources = append(sources, filepath.Join(dir, name, file))
				}
			} else {
				sources = append(sources, filepath.Join(dir, name))
			}
			for _, source := range sources {
				run.write(source, payload)
			}
			size := int64(len(payload) * len(sources))
			torrent.Set(clientID, rtorrenttest.Torrent{"d.name": name, "d.complete": true, "d.completed_bytes": size,
				"d.size_bytes": size, "d.left_bytes": int64(0), "d.ratio": int64(500), "d.timestamp.finished": time.Now().Unix()})
		} else {
			files := []string{offer.title + ".mkv"}
			if scenario.pack {
				files = nil
				for _, ep := range episodes() {
					number := fmt.Sprintf(".S01E%02d.", ep.Number)
					files = append(files, strings.Replace(offer.title, ".S01.", number, 1)+".mkv")
				}
			}
			for _, name := range files {
				run.write(filepath.Join(nzb.root, nzbfast.TVCategory, downloadID, name), payload)
			}
			nzb.complete(downloadID)
		}

		run.wait(step+" / completion, import hand-off and activity history", func() bool {
			row = readDownloads()
			return row != nil && row.Phase == download.PhaseImported
		})
		if submissions() != count {
			t.Fatalf("%s / restart: got %d client submissions, want %d", step, submissions(), count)
		}
		if scenario.torrent && scenario.pack {
			queue := decode[gen.DownloadTargetPage](t, run.call(step+" / seeding pack queue", "GET", "/api/v1/download-targets?view=queue", "", 200))
			found := 0
			for _, target := range queue.Items {
				if target.DownloadId.String() != row.ID {
					continue
				}
				if target.TorrentPack == nil || target.TorrentPack.Retention != gen.DownloadTorrentRetentionSeeding {
					t.Fatal("queue target lacks the shared torrent seeding state")
				}
				found++
			}
			if found != wantEpisodes {
				t.Fatalf("queue has %d pack targets, want %d", found, wantEpisodes)
			}
		}
		if torrent != nil && (row.Private == nil || *row.Private || row.SeedObligation == nil || row.SeedObligation.MinRatio != 1) {
			t.Fatalf("%s / public torrent classification or seed obligation: private=%v obligation=%+v",
				step, row.Private, row.SeedObligation)
		}

		history := decode[gen.DownloadTargetPage](t, run.call(step+" / download history", "GET", "/api/v1/download-targets?view=history", "", 200))
		var importedTargets int
		for _, target := range history.Items {
			if target.DownloadId.String() == downloadID && target.Outcome == gen.DownloadTargetRowOutcomeImported &&
				target.ReleaseTitle == offer.title && valueOf(target.SeriesId) == series.Id {
				importedTargets++
			}
		}
		if importedTargets != wantEpisodes {
			t.Fatalf("%s / download history: %d imported targets, want %d", step, importedTargets, wantEpisodes)
		}

		var files []*ent.CatalogFile
		for _, ep := range episodes() {
			if valueOf(ep.Coverage) != "complete" || ep.FileIds == nil || len(*ep.FileIds) != 1 {
				t.Fatalf("%s / episode %d coverage: %+v", step, ep.Number, ep)
			}
			file := run.core.store.Catalog.CatalogFile.GetX(t.Context(), (*ep.FileIds)[0])
			if cutoffFile != nil && ep.Number == 3 {
				if file.ID != cutoffFile.ID {
					t.Fatal("already good episode was replaced by the pack")
				}
				run.wantFile("already good episode", filepath.Join(h.config.TVLibraryDir, file.Path), e111Payload("incumbent"))
				continue
			}
			base := fmt.Sprintf("Quiet Harbor - S01E%02d - %s.mkv", ep.Number, ep.Title)
			if scenario.daily {
				base = "Quiet Harbor - 2021-01-03 - Pilot.mkv"
			}
			if filepath.Base(file.Path) != base {
				t.Fatalf("%s / library naming: got %q, want %q", step, file.Path, base)
			}
			run.wantFile(step+" / library file", filepath.Join(h.config.TVLibraryDir, file.Path), payload)
			files = append(files, file)
		}
		run.wait(step+" / Jellyfin refresh", func() bool { return refreshes.Load() >= int32(count) })
		if got := refreshes.Load(); got != int32(count) {
			t.Fatalf("%s / Jellyfin refresh: got %d requests, want %d", step, got, count)
		}
		return imported{row, files, sources}
	}

	original := acquire("first release", first, 1)
	if scenario.pack {
		if improvableFile != nil {
			path := filepath.Join(bin, improvableFile.RootFolderID, improvableFile.Path)
			run.wait("first pack retires the improvable episode", func() bool {
				data, err := os.ReadFile(path)
				return err == nil && bytes.Equal(data, e111Payload("incumbent"))
			})
		}
		run.wait("pack / one import notification", func() bool { return notices.Load() >= 1 })
		if scenario.torrent {
			wantDownloadNotice(t, run.core.store.Catalog, original.row.ID, contract.FileImported, "Episode 1: Imported", "Episode 2: Upgraded")
		} else {
			wantDownloadNotice(t, run.core.store.Catalog, original.row.ID, contract.FileImported, "Episode 1: Imported", "Episode 2: Imported")
		}
		if notices.Load() != 1 {
			t.Fatalf("pack / delivered %d import notifications, want one", notices.Load())
		}
		replacement := acquire("pack upgrade", scenario.offer("upgrade", "1080p.WEB-DL"), 2)
		for i, old := range original.files {
			if replacement.files[i].ID == old.ID {
				t.Fatalf("pack upgrade / episode %d kept its old file", i+1)
			}
			recycled := filepath.Join(bin, old.RootFolderID, old.Path)
			run.wait("pack upgrade / retire originals to configured recycle bin", func() bool {
				data, err := os.ReadFile(recycled)
				return err == nil && bytes.Equal(data, e111Payload(first.id))
			})
		}
		wantDownloadNotice(t, run.core.store.Catalog, replacement.row.ID, contract.FileImported, "Episode 1: Upgraded", "Episode 2: Upgraded")
		run.wait("pack upgrade / one import notification", func() bool { return notices.Load() >= 2 })
		if notices.Load() != 2 {
			t.Fatalf("pack upgrade / delivered %d import notifications in total, want two", notices.Load())
		}
		if scenario.torrent {
			run.restart()
			for _, pack := range []imported{original, replacement} {
				if !torrent.Present(pack.row.ClientID) || torrent.Counts().Erases != 0 {
					t.Fatal("torrent pack was removed before the whole-torrent obligation was met")
				}
				for _, source := range pack.sources {
					id := first.id
					if pack.row.ID == replacement.row.ID {
						id = "upgrade"
					}
					run.wantFile("unchanged seeding payload", source, e111Payload(id))
				}
				current := run.core.store.Catalog.Download.GetX(t.Context(), pack.row.ID)
				if current.Retention != download.RetentionSeeding || current.OutputPath == "" {
					t.Fatalf("torrent pack retention after restart: %s", current.Retention)
				}
			}
			torrent.Set(original.row.ClientID, rtorrenttest.Torrent{"d.ratio": int64(1500)})
			run.wait("remove original pack once its ratio is met", func() bool {
				for _, source := range original.sources {
					if _, err := os.Stat(source); !os.IsNotExist(err) {
						return false
					}
				}
				return !torrent.Present(original.row.ClientID)
			})
			if torrent.Counts().Erases != 1 || !torrent.Present(replacement.row.ClientID) {
				t.Fatal("expected exactly one removal while the replacement still seeds")
			}
		}
		return
	}

	cutoffUnmet := func() int {
		return len(decode[gen.WantedPage](t, run.call("read cutoff-unmet episodes", "GET", "/api/v1/wanted/cutoff-unmet?mediaKind=tv", "", 200)).Items)
	}
	if got := cutoffUnmet(); got != 1 {
		t.Fatalf("before upgrade / %d episodes below cutoff, want one", got)
	}
	better := scenario.offer("upgrade", "1080p.WEB-DL")
	replacement := acquire("upgrade", better, 2)
	old, current := original.files[0], replacement.files[0]
	if current.ID == old.ID {
		t.Fatalf("upgrade / the replacement reused catalog file %d", old.ID)
	}
	recycled := filepath.Join(bin, old.RootFolderID, old.Path)
	run.wait("upgrade / retire original to configured recycle bin", func() bool {
		data, err := os.ReadFile(recycled)
		return err == nil && bytes.Equal(data, e111Payload(first.id))
	})
	if torrent != nil {
		if !torrent.Present(original.row.ClientID) || torrent.Counts().Erases != 0 {
			t.Fatal("upgrade / old public torrent was removed before meeting its seed ratio")
		}
		run.wantFile("upgrade / old seeding payload", original.sources[0], e111Payload(first.id))
		torrent.Set(original.row.ClientID, rtorrenttest.Torrent{"d.ratio": int64(1500)})
		run.wait("seeding / remove old torrent after its ratio is met", func() bool {
			_, err := os.Stat(original.sources[0])
			return !torrent.Present(original.row.ClientID) && os.IsNotExist(err)
		})
		if !torrent.Present(replacement.row.ClientID) || torrent.Counts().Erases != 1 {
			t.Fatal("seeding / expected only the original torrent to be removed")
		}
		run.wantFile("seeding / upgraded library file", filepath.Join(h.config.TVLibraryDir, current.Path), e111Payload(better.id))
	}
	above := scenario.offer("above-cutoff", "1080p.BluRay")
	run.poll(indexer, "cutoff / evaluate higher-quality release", above)
	rejected := run.core.store.Catalog.GrabDecision.Query().Where(grabdecision.TitleEQ(above.title)).OnlyX(t.Context())
	if rejected.Verdict != grabdecision.VerdictRejected || !slices.Contains(rejected.Codes, "CutoffMet") {
		t.Fatalf("cutoff / expected the Blu-ray release to be rejected at cutoff: %s %v", rejected.Verdict, rejected.Codes)
	}
	if wanted() != 0 || cutoffUnmet() != 0 || len(downloadIDs()) != 2 || submissions() != 2 {
		t.Fatal("cutoff / covered episode remained wanted or another release was grabbed")
	}
	run.wantFile("cutoff / keep installed upgrade", filepath.Join(h.config.TVLibraryDir, current.Path), e111Payload(better.id))
}

func (run *e111Run) call(step, method, path, body string, status int) *httptest.ResponseRecorder {
	run.Helper()
	w := run.send(method, path, body, run.owner)
	if w.Code != status {
		run.Fatalf("%s / %s %s: got HTTP %d, want %d: %s", step, method, path, w.Code, status, w.Body)
	}
	return w
}

func (run *e111Run) must(step string, err error) {
	run.Helper()
	if err != nil {
		run.Fatalf("%s: %v", step, err)
	}
}

func (run *e111Run) start() {
	run.Helper()
	run.core.scheduler.MaxSleep = 100 * time.Millisecond
	run.must("start composed application", run.core.Start(context.Background()))
	run.running = true
}

func (run *e111Run) stop() {
	run.Helper()
	if run.running {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		run.running = false
		if err := run.core.Stop(ctx); err != nil {
			run.Errorf("stop composed application: %v", err)
		}
	}
}

func (run *e111Run) restart() {
	run.Helper()
	run.stop()
	run.reopen()
	run.start()
}

func (run *e111Run) wait(step string, condition func() bool) {
	run.Helper()
	// The parallel scenarios all start their first media probe together. On a
	// CI runner with the race detector that alone takes about 20 seconds.
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	catalog := run.core.store.Catalog
	for _, row := range catalog.Download.Query().AllX(run.Context()) {
		run.Logf("download %s: %s / %s", row.ReleaseTitle, row.Phase, row.Detail)
	}
	for _, row := range catalog.GrabDecision.Query().AllX(run.Context()) {
		run.Logf("decision %s (%s): %s %v", row.Title, row.Quality, row.Verdict, row.Codes)
	}
	run.Fatalf("%s: timed out", step)
}

func (run *e111Run) poll(indexer *e111Indexer, step string, offers ...e111Offer) {
	run.Helper()
	ctx, db := run.Context(), run.core.store
	indexer.publish(offers)
	old := db.Catalog.Schedule.GetX(ctx, run.key)
	// Advance the existing RSS schedule's due timestamp, as in the automatic
	// indexer tests. The interval, overlap rule, dispatch and workers stay real.
	run.must(step+" / advance RSS clock", db.Catalog.Schedule.UpdateOneID(run.key).SetNextRunAtMs(time.Now().UnixMilli()).Exec(ctx))
	run.wait(step+" / scheduled RSS poll", func() bool {
		row := db.Catalog.Schedule.GetX(ctx, run.key)
		if row.LastJobID == nil || valueOf(row.LastJobID) == valueOf(old.LastJobID) {
			return false
		}
		job, err := db.Queue.JobGet(ctx, *row.LastJobID)
		run.must(step+" / read RSS job", err)
		return job.State == rivertype.JobStateCompleted
	})

	rows := db.Catalog.IndexerDiscoveredRelease.Query().Where(indexerdiscoveredrelease.IndexerIDEQ(strings.TrimPrefix(run.key, "rss:indexer:"))).AllX(ctx)
	var ids []int
	for _, offer := range offers {
		i := slices.IndexFunc(rows, func(row *ent.IndexerDiscoveredRelease) bool { return row.Release.Title == offer.title })
		if i == -1 {
			run.Fatalf("%s / RSS discovery: missing %q in %d discovered rows", step, offer.title, len(rows))
		}
		ids = append(ids, rows[i].ID)
	}
	run.wait(step+" / RSS evaluation", func() bool {
		jobs, err := db.Queue.JobList(ctx, river.NewJobListParams().Kinds(managed.IndexerEvaluateArgs{}.Kind()).States(rivertype.JobStateCompleted))
		run.must(step+" / read RSS evaluation jobs", err)
		for _, job := range jobs.Jobs {
			var args managed.IndexerEvaluateArgs
			run.must(step+" / decode RSS evaluation", json.Unmarshal(job.EncodedArgs, &args))
			if len(ids) == len(args.IDs) && slices.Equal(ids, args.IDs) {
				return true
			}
		}
		return false
	})
}

func (run *e111Run) write(path string, payload []byte) {
	run.Helper()
	run.must("complete client / create payload directory", os.MkdirAll(filepath.Dir(path), 0700))
	run.must("complete client / write payload", os.WriteFile(path, payload, 0600))
}

func (run *e111Run) wantFile(step, path string, want []byte) {
	run.Helper()
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, want) {
		run.Fatalf("%s: unexpected payload at %s (%d bytes, %v)", step, path, len(data), err)
	}
}

func e111Payload(id string) []byte {
	return bytes.Repeat([]byte("synthetic TV payload "+id+"\n"), 20_000)
}

func e111Server(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server.URL
}

func (run *e111Run) notifications(pack bool) (*atomic.Int32, *atomic.Int32) {
	run.Helper()
	var refreshes, notices atomic.Int32
	url := e111Server(run.T, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Library/Media/Updated":
			var data struct {
				Updates []struct{ Path, UpdateType string }
			}
			err := json.NewDecoder(r.Body).Decode(&data)
			folder := filepath.Join(run.config.TVLibraryDir, "tvdb-101")
			if err != nil || len(data.Updates) == 0 {
				run.Errorf("Jellyfin refresh / empty or invalid update: %+v, %v", data, err)
			}
			for _, update := range data.Updates {
				if update.Path != folder && !strings.HasPrefix(update.Path, folder+string(filepath.Separator)) {
					run.Errorf("Jellyfin refresh / path %q is outside %q", update.Path, folder)
				}
			}
			refreshes.Add(1)
		case "/webhook":
			notices.Add(1)
		default:
			run.Errorf("notification delivery / unexpected path %q", r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	run.call("configure Jellyfin refresh", "POST", "/api/v1/notification-targets",
		fmt.Sprintf(`{"name":"TV refresh","driver":"jellyfin","urls":[%q],"message":{"accessToken":"synthetic-token"},
			"subscriptions":[{"eventPattern":"file.*"}]}`, url), 201)
	if pack {
		run.call("subscribe to completed pack imports", "POST", "/api/v1/notification-targets",
			fmt.Sprintf(`{"name":"TV notifications","driver":"webhook","urls":[%q],
				"subscriptions":[{"eventPattern":%q}]}`, url+"/webhook", contract.FileImported), 201)
	}
	return &refreshes, &notices
}
