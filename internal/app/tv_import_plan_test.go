package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// countingRoots reports whether planning touched the download directory.
type countingRoots struct {
	mediaRoots
	calls      int
	categories []string
}

func (roots *countingRoots) DownloadDir(storage, category, marker string) (string, error) {
	roots.calls++
	roots.categories = append(roots.categories, category)
	return roots.mediaRoots.DownloadDir(storage, category, marker)
}

type tvImportFixture struct {
	*testing.T
	app     *App
	web     *identityHarness
	library string
	series  int64
	slot    *ent.ItemSlot
	info    *ent.EpisodeInfo
	place   *ent.TitleSlot
}

const tvImportContent = "synthetic episode payload"

func newTVImportFixture(t *testing.T, database store.DatabaseConfig, extraEpisodes ...model.TVCatalogEpisode) tvImportFixture {
	t.Helper()
	var library string
	h := openIdentityApp(t, func(config *Config) {
		config.Database = database
		library = filepath.Join(filepath.Dir(config.LibraryDir), "television")
		config.TVLibraryDir = library
		if err := os.Mkdir(library, 0700); err != nil {
			t.Fatal(err)
		}
	})
	ctx, app := t.Context(), h.core
	aired := "2021-01-10"
	series, _, err := tvcatalog.IngestTVSeries(ctx, app.store, model.TVCatalogSeries{
		TVDBID: 101, Title: "Harbor Signal", Airing: metadatarepo.TVDBAiring{OriginalCountry: "US", AirsTime: "20:00"},
		Seasons: []model.TVCatalogSeason{{TVDBID: 201, Number: 1, Episodes: append([]model.TVCatalogEpisode{
			{TVDBID: 302, Title: "Low: Tide?", Number: 2, AirDate: &aired},
		}, extraEpisodes...)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	episode, err := app.store.TVEpisodeByTVDBID(ctx, 302)
	if err != nil {
		t.Fatal(err)
	}
	profile := app.store.Catalog.QualityProfile.Query().AllX(ctx)
	f := tvImportFixture{T: t, app: app, web: h, library: library, series: series.ID}
	for _, row := range profile {
		if row.Name != tv.MonitoringProfileName {
			continue
		}
		err = app.store.Transact(ctx, func(tx *store.Tx) error {
			f.slot, _, err = tvcatalog.SetTVEpisodeMonitoring(ctx, tx, model.TVMonitoringInput{SeriesID: series.ID, EpisodeID: episode.ID,
				QualityProfileID: row.ID, RootFolderID: tv.MonitoringRootID, SlotDefinitionID: tv.MonitoringSlotID, Path: "shows/tvdb-101", Monitored: true})
			return err
		})
	}
	if err != nil || f.slot == nil {
		t.Fatalf("monitor the fixture episode: %v", err)
	}
	f.info = app.store.Catalog.EpisodeInfo.GetX(ctx, episode.ID)
	f.place = app.store.Catalog.TitleSlot.GetX(ctx, f.slot.TitleSlotID)
	return f
}

// download adds an active download whose directory holds the named files.
func (f tvImportFixture) download(release string, names ...string) (*ent.Download, string) {
	f.Helper()
	ctx := f.Context()
	// One download is active per slot; retire the previous one.
	if err := f.app.store.Catalog.Download.Update().Where(downloadrow.DownloadNonTerminal()).
		SetPhase(download.PhaseFailed).Exec(ctx); err != nil {
		f.Fatal(err)
	}
	var row *ent.Download
	err := f.app.store.Transact(ctx, func(tx *store.Tx) error {
		var err error
		row, _, err = tvcatalog.ClaimTVGrab(ctx, tx, f.slot.ID, model.Release{Protocol: model.ProtocolUsenet, ID: "managed:fixture:" + uuid.NewString(),
			Title: release, NZBURL: "http://127.0.0.1/api?t=get&id=fixture"})
		if err != nil {
			return err
		}
		row, err = tvcatalog.ClaimTVAddIntent(ctx, tx, row.ID, row.Version)
		return err
	})
	if err != nil {
		f.Fatal(err)
	}
	storage := filepath.Join(f.app.downloadDir, nzbfast.TVCategory, row.ID)
	if err := os.MkdirAll(storage, 0700); err != nil {
		f.Fatal(err)
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(storage, name), []byte(tvImportContent), 0600); err != nil {
			f.Fatal(err)
		}
	}
	return row, storage
}

func (f tvImportFixture) plan(payload placement.Effect) (journal store.TVImportJournal, err error) {
	err = f.app.store.Transact(f.Context(), func(tx *store.Tx) error {
		journal, err = (attempt{app: f.app}).tvAttempt().PlanImport(f.Context(), tx, payload)
		return err
	})
	return journal, err
}

func (f tvImportFixture) planFile(release, name string) (store.TVImportJournal, error) {
	f.Helper()
	row, storage := f.download(release, name)
	payload, err := (attempt{app: f.app}).tvAttempt().InspectImport(f.Context(), row, storage)
	if err != nil {
		f.Fatal(err)
	}
	return f.plan(payload)
}

func (f tvImportFixture) must(err error) {
	f.Helper()
	if err != nil {
		f.Fatal(err)
	}
}

const (
	tvImportRelease = "Harbor.Signal.S01E02.1080p.WEB-DL"
	tvImportFile    = tvImportRelease + ".MKV"
	tvImportName    = "Harbor Signal - S01E02 - Low - Tide.mkv"
)

func TestTVImportPlan(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, ctx := newTVImportFixture(t, database), t.Context()
		row, storage := f.download(tvImportRelease, tvImportFile, "notes.nfo")
		payload, err := (attempt{app: f.app}).tvAttempt().InspectImport(ctx, row, storage)
		f.must(err)
		journal, err := f.plan(payload)
		f.must(err)
		digest := sha256.Sum256([]byte(tvImportContent))
		want := store.TVImportJournal{RootFolderID: tv.MonitoringRootID, SourcePath: nzbfast.TVCategory + "/" + row.ID + "/" + tvImportFile,
			LibraryPath: "shows/tvdb-101/Season 1/" + tvImportName, SHA256: hex.EncodeToString(digest[:]), SizeBytes: int64(len(tvImportContent))}
		if journal != want {
			t.Fatalf("journal = %+v, want %+v", journal, want)
		}
		if entries, err := os.ReadDir(f.library); err != nil || len(entries) != 1 {
			t.Errorf("planning changed the library: %v, %v", entries, err)
		}

		// The store accepts the plan, and the written journal is final.
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			row, _, err = tvcatalog.RecordTVObservation(ctx, tx, row.ID, row.Version, store.TVObservation{Phase: download.PhaseImporting, Journal: &journal})
			return err
		}))
		if _, err := (attempt{app: f.app}).tvAttempt().InspectImport(ctx, row, storage); !errors.Is(err, store.ErrTVJournalImmutable) {
			t.Errorf("inspect a journaled download: %v", err)
		}
		if _, err := f.plan(payload); !errors.Is(err, store.ErrTVJournalImmutable) {
			t.Errorf("plan a journaled download: %v", err)
		}
	})
}

func TestTVImportReadsOnlyTVCategory(t *testing.T) {
	f, ctx := newTVImportFixture(t, store.DatabaseConfig{}), t.Context()
	row, storage := f.download(tvImportRelease, tvImportFile)
	// The movie category holds a different video under the same download ID.
	movies := filepath.Join(f.app.downloadDir, nzbfast.MovieCategory, row.ID)
	f.must(os.MkdirAll(movies, 0700))
	f.must(os.WriteFile(filepath.Join(movies, tvImportFile), []byte("synthetic movie payload"), 0600))
	roots := &countingRoots{mediaRoots: f.app.files}
	f.app.files = roots

	payload, err := (attempt{app: f.app}).tvAttempt().InspectImport(ctx, row, storage)
	f.must(err)
	journal, err := f.plan(payload)
	f.must(err)
	digest := sha256.Sum256([]byte(tvImportContent))
	if journal.SourcePath != "bonnyread-tv/"+row.ID+"/"+tvImportFile || journal.SHA256 != hex.EncodeToString(digest[:]) {
		t.Errorf("planned another category's payload: %+v", journal)
	}
	if _, err := (attempt{app: f.app}).tvAttempt().InspectImport(ctx, row, movies); err == nil {
		t.Error("the TV planner accepted movie storage")
	}
	f.must(os.RemoveAll(storage))
	if _, err := (attempt{app: f.app}).tvAttempt().InspectImport(ctx, row, storage); err == nil {
		t.Error("the TV planner fell back to the movie category")
	}
	for _, category := range roots.categories {
		if category != nzbfast.TVCategory {
			t.Errorf("the TV planner opened category %q", category)
		}
	}

	movie := attempt{app: f.app}
	if effect, err := movie.inspectImportPayload(ctx, row.ID, movies); err != nil ||
		filepath.ToSlash(effect.Source) != "bonnyread-movies/"+row.ID+"/"+tvImportFile {
		t.Errorf("movie inspection changed its default: %+v, %v", effect, err)
	}
	if _, err := movie.inspectImportPayload(ctx, row.ID, storage); err == nil {
		t.Error("movie inspection accepted TV storage")
	}
}

func TestTVImportPlanDestinations(t *testing.T) {
	f, ctx := newTVImportFixture(t, store.DatabaseConfig{}), t.Context()
	catalog := f.app.store.Catalog
	expect := func(name, release, file, want string) {
		t.Helper()
		if journal, err := f.planFile(release, file); err != nil || journal.LibraryPath != want {
			t.Errorf("%s: path %q, %v; want %q", name, journal.LibraryPath, err, want)
		}
	}
	const series = "shows/tvdb-101/"
	f.must(catalog.SlotDefinition.UpdateOneID(tv.MonitoringSlotID).SetSeasonFolder(false).Exec(ctx))
	expect("slot definition preference", tvImportRelease, tvImportFile, series+tvImportName)
	f.must(f.place.Update().SetSeasonFolder(true).Exec(ctx))
	expect("title slot preference", tvImportRelease, tvImportFile, series+"Season 1/"+tvImportName)
	f.must(catalog.SlotDefinition.UpdateOneID(tv.MonitoringSlotID).ClearSeasonFolder().Exec(ctx))
	f.must(f.place.Update().ClearSeasonFolder().Exec(ctx))
	expect("default preference", tvImportRelease, tvImportFile, series+"Season 1/"+tvImportName)
	expect("obfuscated file", tvImportRelease, "b7e2f9047c1d4a5e9f3056a8c2d1e0f4.mkv", series+"Season 1/"+tvImportName)

	f.must(catalog.AltTitle.Create().SetEntityID(*catalog.Title.GetX(ctx, f.place.TitleID).EntityID).SetTitle("Port Beacon").SetCleanTitle("port beacon").
		SetSource(alttitle.SourceUser).SetUsage(alttitle.UsageAll).Exec(ctx))
	expect("known alias", tvImportRelease, "Port.Beacon.S01E02.mp4", series+"Season 1/"+strings.TrimSuffix(tvImportName, "mkv")+"mp4")

	f.must(catalog.Title.UpdateOneID(f.place.TitleID).SetSeriesType(title.SeriesTypeDaily).Exec(ctx))
	expect("daily series", tvImportRelease, tvImportFile, series+"Season 1/Harbor Signal - 2021-01-10 - Low - Tide.mkv")
	daily := series + "Season 1/Harbor Signal - 2021-01-10 - Low - Tide.mkv"
	expect("daily file by air date", "Harbor.Signal.2021.01.10.1080p", "Harbor.Signal.2021.01.10.1080p.mkv", daily)
	// Daily download sources need both names to identify the same episode.
	for _, file := range []string{"xK3s9Qe4Lw.mkv", "Harbor.Signal.2021.01.11.mkv", "Harbor.Signal.2021.01.10.Part.2.mkv", "Harbor.Signal.Extra.2021.01.10.mkv",
		"Harbor.Signal.2021.01.10-11.mkv", "Mountain.Signal.2021.01.10.E02.mkv", "Mountain.Signal.S01E02.2021.01.10.mkv",
		"Harbor.Signal.2021.01.10.E02-E03.mkv"} {
		if _, err := f.planFile("Harbor.Signal.2021.01.10.1080p", file); !errors.Is(err, tv.ErrImportMismatch) {
			t.Errorf("daily %s: %v", file, err)
		}
	}
	// Another episode with the same air date makes the date ambiguous.
	sameDay := "2021-01-10"
	second, err := f.app.store.CreateTVEpisode(ctx, store.TVEpisodeInput{SeasonID: f.info.SeasonID, TVDBID: 303, Title: "Second Show",
		EpisodeNumber: 3, AirDate: &sameDay})
	f.must(err)
	if _, err := f.planFile("Harbor.Signal.2021.01.10.1080p", "Harbor.Signal.2021.01.10.1080p.mkv"); !errors.Is(err, tv.ErrImportMismatch) ||
		!errors.Is(err, tv.ErrDailyAmbiguous) {
		t.Errorf("ambiguous daily air date: %v", err)
	}
	expect("daily part despite shared date", "Harbor.Signal.2021.01.10.Part.1.1080p", "Harbor.Signal.S01E02.mkv", daily)
	if _, err := f.planFile("Harbor.Signal.2021.01.10.Part.2.1080p", "Harbor.Signal.S01E02.mkv"); !errors.Is(err, tv.ErrImportMismatch) {
		t.Errorf("daily release part contradicts filename: %v", err)
	}
	f.must(catalog.Item.DeleteOneID(second.ID).Exec(ctx))
	f.must(catalog.Title.UpdateOneID(f.place.TitleID).SetSeriesType(title.SeriesTypeStandard).Exec(ctx))

	f.must(catalog.Item.UpdateOneID(f.slot.ItemID).SetTitle("TBA").Exec(ctx))
	expect("unknown episode title", tvImportRelease, tvImportFile, series+"Season 1/Harbor Signal - S01E02 - TBA.mkv")
	f.must(catalog.Item.UpdateOneID(f.slot.ItemID).SetTitle("Low: Tide?").Exec(ctx))

	// Scene numbers never affect the name; canonical numbers are read again
	// after the payload was inspected.
	row, storage := f.download("Harbor.Signal.S01E05.1080p", "Harbor.Signal.S01E05.mkv")
	payload, err := (attempt{app: f.app}).tvAttempt().InspectImport(ctx, row, storage)
	f.must(err)
	if _, err := f.plan(payload); !errors.Is(err, tv.ErrImportMismatch) {
		t.Errorf("plan before renumbering: %v", err)
	}
	f.must(f.info.Update().SetEpisodeNumber(5).SetSceneSeason(3).SetSceneEpisode(9).Exec(ctx))
	if journal, err := f.plan(payload); err != nil || journal.LibraryPath != series+"Season 1/Harbor Signal - S01E05 - Low - Tide.mkv" {
		t.Errorf("plan after renumbering: %+v, %v", journal, err)
	}
	for _, file := range []string{tvImportFile, "xK3s9Qe4Lw.mkv"} {
		if _, err := f.planFile(tvImportRelease, file); !errors.Is(err, tv.ErrImportMismatch) {
			t.Errorf("%s with the old number: %v", file, err)
		}
	}
}

func TestTVImportPlanRejections(t *testing.T) {
	f, ctx := newTVImportFixture(t, store.DatabaseConfig{}), t.Context()
	catalog := f.app.store.Catalog
	for _, file := range []string{"Mountain.Signal.S01E02.mkv", "Harbor.Signal.S01E03.mkv", "Harbor.Signal.S01E02E03.mkv"} {
		if _, err := f.planFile(tvImportRelease, file); !errors.Is(err, tv.ErrImportMismatch) {
			t.Errorf("%s: %v", file, err)
		}
	}
	if _, err := f.planFile("Harbor.Signal.1080p.WEB-DL", "xK3s9Qe4Lw.mkv"); !errors.Is(err, tv.ErrImportMismatch) {
		t.Errorf("neither name identifies the episode: %v", err)
	}

	for name, files := range map[string][]string{"no video": {"notes.nfo"}, "two videos": {tvImportFile, "other.mkv"}} {
		row, storage := f.download(tvImportRelease, files...)
		if _, err := (attempt{app: f.app}).tvAttempt().InspectImport(ctx, row, storage); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	row, storage := f.download(tvImportRelease)
	outside := filepath.Join(t.TempDir(), "outside.mkv")
	f.must(os.WriteFile(outside, []byte(tvImportContent), 0600))
	f.must(os.Symlink(outside, filepath.Join(storage, tvImportFile)))
	if _, err := (attempt{app: f.app}).tvAttempt().InspectImport(ctx, row, storage); err == nil {
		t.Error("a symlinked payload was accepted")
	}
	if _, err := (attempt{app: f.app}).tvAttempt().InspectImport(ctx, row, filepath.Dir(storage)); err == nil {
		t.Error("storage outside the download's directory was accepted")
	}

	row, storage = f.download(tvImportRelease, tvImportFile)
	payload, err := (attempt{app: f.app}).tvAttempt().InspectImport(ctx, row, storage)
	f.must(err)
	reject := func(name string, want error, set, undo func() error) {
		t.Helper()
		f.must(set())
		if _, err := f.plan(payload); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", name, err, want)
		}
		f.must(undo())
	}
	reject("tombstoned episode", tv.ErrImportUnavailable,
		func() error {
			return catalog.Item.UpdateOneID(f.slot.ItemID).SetCatalogState(item.CatalogStateTombstoned).Exec(ctx)
		},
		func() error {
			return catalog.Item.UpdateOneID(f.slot.ItemID).SetCatalogState(item.CatalogStateComplete).Exec(ctx)
		})
	reject("unsafe series path", tv.ErrImportName,
		func() error { return f.place.Update().SetPath("../escape").Exec(ctx) },
		func() error { return f.place.Update().SetPath(f.place.Path).Exec(ctx) })
	marker := filepath.Join(f.library, placement.RootMarker)
	original, err := os.ReadFile(marker)
	f.must(err)
	restore := func() error { return os.WriteFile(marker, original, 0600) }
	reject("another library's marker", tv.ErrImportRoot,
		func() error { return os.WriteFile(marker, []byte(uuid.NewString()+"\n"), 0600) }, restore)
	reject("missing marker", tv.ErrImportRoot, func() error { return os.Remove(marker) }, restore)
	if os.Geteuid() != 0 {
		reject("unwritable root", tv.ErrImportRoot,
			func() error { return os.Chmod(f.library, 0500) }, func() error { return os.Chmod(f.library, 0700) })
	}

	// The root is the slot's current one, not the one at grab time.
	other := filepath.Join(filepath.Dir(f.library), "read-only-tv")
	f.must(os.Mkdir(other, 0700))
	readOnly := catalog.RootFolder.Create().SetID("tv-read-only").SetPath(other).SetMediaKind("tv").SetMarker(uuid.New()).SetReadOnly(true).SaveX(ctx)
	reject("read-only root", tv.ErrImportRoot,
		func() error { return f.place.Update().SetRootFolderID(readOnly.ID).Exec(ctx) },
		func() error { return f.place.Update().SetRootFolderID(tv.MonitoringRootID).Exec(ctx) })
	_, err = f.plan(payload)
	f.must(err)

	f.must(catalog.Download.UpdateOneID(row.ID).SetPhase(download.PhaseFailed).Exec(ctx))
	if _, err := f.plan(payload); !errors.Is(err, store.ErrTVTransitionForbidden) {
		t.Errorf("finished download: %v", err)
	}
}

func TestTVImportPlanRestoredBeforeIO(t *testing.T) {
	f := newTVImportFixture(t, store.DatabaseConfig{})
	ctx := context.Background()
	row, storage := f.download(tvImportRelease, tvImportFile)
	payload, err := (attempt{app: f.app}).tvAttempt().InspectImport(ctx, row, storage)
	f.must(err)
	// A sanitized backup clears the immutable URL directly in the database.
	_, err = f.app.store.State.DB.ExecContext(ctx, "UPDATE downloads SET nzb_url = '' WHERE id = ?", row.ID)
	f.must(err)
	row = f.app.store.Catalog.Download.GetX(ctx, row.ID)
	roots := &countingRoots{mediaRoots: f.app.files}
	f.app.files = roots
	if _, err := (attempt{app: f.app}).tvAttempt().InspectImport(ctx, row, storage); !errors.Is(err, store.ErrTVDownloadRestored) || roots.calls != 0 {
		t.Errorf("inspect a restored download: %v after %d file calls", err, roots.calls)
	}
	// With the library gone, any root access would report another error.
	f.must(os.RemoveAll(f.library))
	if _, err := f.plan(payload); !errors.Is(err, store.ErrTVDownloadRestored) {
		t.Errorf("plan a restored download: %v", err)
	}
}

// Stored TV schemes resolve per DOM-044: the TitleSlot's override, else the
// TV root's default, else the built-in scheme (IMP-067).
func TestTVImportPlanStoredSchemes(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, ctx := newTVImportFixture(t, database), t.Context()
		app := f.app
		text := func(value string) *string { return &value }
		tvKind := gen.NamingSchemeInputTV
		options := gen.NamingOptions{Rename: true, ColonMode: gen.NamingOptionsColonModeDash, IllegalMode: gen.NamingOptionsIllegalModeReplace}
		rootScheme, err := app.CreateNamingScheme(ctx, gen.NamingSchemeInput{Name: "Compact", Kind: &tvKind, Options: options,
			Templates: gen.NamingTemplates{ContainerFolder: "{Series Title}", File: "{Series Title} {season:0}x{episode:00}",
				SeasonFolder: text("S{season:00}")}})
		f.must(err)
		if rootScheme.Kind != gen.NamingSchemeKindTV || valueOf(rootScheme.Templates.SeasonFolder) != "S{season:00}" {
			t.Fatalf("created scheme = %+v", rootScheme)
		}
		if _, err := app.CreateNamingScheme(ctx, gen.NamingSchemeInput{Name: "Bad", Kind: &tvKind, Options: options,
			Templates: gen.NamingTemplates{ContainerFolder: "{Series Title}", File: "{Movie Title}"}}); err == nil {
			t.Error("a TV scheme with a movie token was saved")
		}
		if _, err := app.CreateNamingScheme(ctx, gen.NamingSchemeInput{Name: "Movie with TV fields", Options: options,
			Templates: gen.NamingTemplates{ContainerFolder: "{Movie Title}", File: "{Movie Title}", FileDaily: text("{Air-Date}")}}); err == nil {
			t.Error("a movie scheme with a TV template was saved")
		}
		listed, err := app.ListNamingSchemes(ctx, "tv")
		f.must(err)
		if len(listed.Schemes) != 2 || listed.Schemes[0].Id != namingsvc.BuiltinTVSchemeID || listed.Schemes[1].Id != rootScheme.Id {
			t.Errorf("TV schemes = %+v", listed.Schemes)
		}
		movies, err := app.ListNamingSchemes(ctx, "")
		f.must(err)
		if len(movies.Schemes) != 1 || movies.Schemes[0].Id != namingsvc.BuiltinMovieSchemeID {
			t.Errorf("movie schemes = %+v", movies.Schemes)
		}
		if _, err := app.SetNamingAssignment(ctx, "", gen.NamingAssignmentInput{SchemeId: nullable.NewNullableWithValue(rootScheme.Id)}); err == nil {
			t.Error("a TV scheme was assigned to the movie root")
		}

		expect := func(name, want string) {
			t.Helper()
			if journal, err := f.planFile(tvImportRelease, tvImportFile); err != nil || journal.LibraryPath != want {
				t.Errorf("%s: path %q, %v; want %q", name, journal.LibraryPath, err, want)
			}
		}
		expect("built-in", "shows/tvdb-101/Season 1/"+tvImportName)
		assignment, err := app.SetNamingAssignment(ctx, "tv", gen.NamingAssignmentInput{SchemeId: nullable.NewNullableWithValue(rootScheme.Id)})
		f.must(err)
		if assignment.EffectiveSchemeId != rootScheme.Id {
			t.Errorf("assignment = %+v", assignment)
		}
		if got, err := app.GetNamingAssignment(ctx, "tv"); err != nil || got.EffectiveSchemeId != rootScheme.Id {
			t.Errorf("read TV assignment = %+v, %v", got, err)
		}
		expect("root default", "shows/tvdb-101/S01/Harbor Signal 1x02.mkv")

		keep, err := app.CreateNamingScheme(ctx, gen.NamingSchemeInput{Name: "Keep names", Kind: &tvKind,
			Options:   gen.NamingOptions{Rename: false, ColonMode: gen.NamingOptionsColonModeSmart, IllegalMode: gen.NamingOptionsIllegalModeReplace},
			Templates: gen.NamingTemplates{ContainerFolder: "{Series Title}", File: "{Series Title} - S{season:00}E{episode:00}"}})
		f.must(err)
		f.must(f.place.Update().SetNamingSchemeID(keep.Id).Exec(ctx))
		expect("title slot override with rename off", "shows/tvdb-101/Season 1/"+tvImportFile)

		for _, id := range []string{rootScheme.Id, keep.Id} {
			var problem *httpapi.Problem
			if err := app.DeleteNamingScheme(ctx, id); !errors.As(err, &problem) || problem.Code != "naming_scheme_assigned" {
				t.Errorf("delete assigned scheme %s: %v", id, err)
			}
		}
		movieKind := gen.NamingSchemeInputMovie
		if _, err := app.ReplaceNamingScheme(ctx, keep.Id, httpapi.NamingETag(keep.Version), gen.NamingSchemeInput{Name: keep.Name, Kind: &movieKind,
			Options: keep.Options, Templates: keep.Templates}); err == nil {
			t.Error("a scheme's kind changed")
		}
		f.must(f.place.Update().ClearNamingSchemeID().Exec(ctx))
		_, err = app.SetNamingAssignment(ctx, "tv", gen.NamingAssignmentInput{SchemeId: nullable.NewNullNullable[string]()})
		f.must(err)
		expect("reset", "shows/tvdb-101/Season 1/"+tvImportName)
		f.must(app.DeleteNamingScheme(ctx, keep.Id))
	})
}
