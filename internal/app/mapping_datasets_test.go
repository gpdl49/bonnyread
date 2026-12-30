package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/mappings"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/scenemapping"
)

func problemStatus(err error) int {
	var p *httpapi.Problem
	if errors.As(err, &p) {
		return p.Status
	}
	return 0
}

func TestMappingDatasetsAPIAndHealth(t *testing.T) {
	checkPlatformEngines(t, checkMappingDatasetsAPIAndHealth)
}

func checkMappingDatasetsAPIAndHealth(t *testing.T, database store.DatabaseConfig) {
	config := indexerTestConfig(t)
	config.Database = database
	app := openTestApp(t, config)
	ctx := t.Context()

	datasets, err := app.ListMappingDatasets(ctx)
	if err != nil || len(datasets) != 3 {
		t.Fatalf("datasets = %+v, %v", datasets, err)
	}
	byID := map[string]gen.MappingDataset{}
	for _, d := range datasets {
		byID[d.Id] = d
	}
	scene, fribb := byID[mappings.SceneDatasetID], byID[mappings.FribbDatasetID]
	if scene.RepoUrl != "" || scene.Stale || fribb.RepoUrl != "https://github.com/Fribb/anime-lists" || fribb.RefreshIntervalMinutes != 360 ||
		byID[mappings.XMLDatasetID].Path != "anime-list.xml" {
		t.Fatalf("defaults = %+v", byID)
	}

	tag := httpapi.NamingETag(scene.Version)
	repo := "https://github.com/example/scene-mappings"
	if _, err := app.UpdateMappingDataset(ctx, mappings.SceneDatasetID, `"99"`, gen.MappingDatasetUpdate{RepoUrl: &repo}); problemStatus(err) != http.StatusPreconditionFailed {
		t.Fatalf("stale tag = %v", err)
	}
	bad := "https://example.com/x"
	if _, err := app.UpdateMappingDataset(ctx, mappings.SceneDatasetID, tag, gen.MappingDatasetUpdate{RepoUrl: &bad}); problemStatus(err) != http.StatusUnprocessableEntity {
		t.Fatalf("bad repo = %v", err)
	}
	off := false
	if _, err := app.UpdateMappingDataset(ctx, mappings.SceneDatasetID, tag, gen.MappingDatasetUpdate{Follow: &off}); problemStatus(err) != http.StatusUnprocessableEntity {
		t.Fatalf("unpinned follow off = %v", err)
	}
	if _, err := app.RefreshMappingDataset(ctx, mappings.SceneDatasetID); problemStatus(err) != http.StatusConflict {
		t.Fatalf("refresh without repo = %v", err)
	}
	saved, err := app.UpdateMappingDataset(ctx, mappings.SceneDatasetID, tag, gen.MappingDatasetUpdate{RepoUrl: &repo})
	if err != nil || saved.RepoUrl != repo || saved.Version != scene.Version+1 || saved.ContributionUrl == nil ||
		*saved.ContributionUrl != repo+"/edit/main/scene-mappings.json" {
		t.Fatalf("saved = %+v, %v", saved, err)
	}
	if _, err := app.RefreshMappingDataset(ctx, mappings.SceneDatasetID); err != nil {
		t.Fatal(err)
	}

	// Local mappings are projected at once and carry a contribution link.
	series, err := app.store.CreateTVSeries(ctx, store.TVSeriesInput{TVDBID: 900001, Title: "Kaiju Academy"})
	if err != nil {
		t.Fatal(err)
	}
	season := 2
	created, err := app.CreateSceneMapping(ctx, gen.SceneMappingCreate{TvdbId: 900001, Title: "Kaiju Gakuen 2", Season: &season})
	if err != nil || created.Origin != gen.SceneMappingOriginUser || created.ParseTerm != "kaijugakuen2" || created.ContributionUrl == nil ||
		created.ContributionRecord == nil || !strings.Contains(*created.ContributionRecord, `"title":"Kaiju Gakuen 2"`) {
		t.Fatalf("created = %+v, %v", created, err)
	}
	parse, search, err := tv.SceneTitles(ctx, app.store.Catalog, series.ID, 2)
	if err != nil || !slices.Equal(parse, []string{"Kaiju Gakuen 2"}) || !slices.Equal(search, []string{"Kaiju Gakuen 2"}) {
		t.Fatalf("season 2 titles = %v %v, %v", parse, search, err)
	}
	if parse, _, _ := tv.SceneTitles(ctx, app.store.Catalog, series.ID, 1); len(parse) != 0 {
		t.Fatalf("season 1 titles = %v", parse)
	}
	listed, err := app.ListSceneMappings(ctx, 900001)
	if err != nil || len(listed) != 1 || listed[0].Id != created.Id {
		t.Fatalf("listed = %+v, %v", listed, err)
	}
	if _, err := app.CreateSceneMapping(ctx, gen.SceneMappingCreate{TvdbId: 900001, Title: "..."}); problemStatus(err) != http.StatusUnprocessableEntity {
		t.Fatalf("invalid = %v", err)
	}
	dataset, err := app.store.Catalog.SceneMapping.Create().SetTvdbID(900001).SetTitle("Upstream").SetParseTerm("upstream").
		SetOrigin(scenemapping.OriginDataset).SetDatasetID(mappings.SceneDatasetID).Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.DeleteSceneMapping(ctx, dataset.ID); problemStatus(err) != http.StatusConflict {
		t.Fatalf("delete dataset mapping = %v", err)
	}
	if err := app.DeleteSceneMapping(ctx, created.Id); err != nil {
		t.Fatal(err)
	}
	if err := app.DeleteSceneMapping(ctx, created.Id); problemStatus(err) != http.StatusNotFound {
		t.Fatalf("delete twice = %v", err)
	}
	if n, _ := app.store.Catalog.AltTitle.Query().Where(alttitle.SceneMappingIDEQ(created.Id)).Count(ctx); n != 0 {
		t.Fatalf("projected rows left = %d", n)
	}
	// The hourly follow job projects the dataset mapping for the series.
	if err := app.mappingService().Follow(ctx); err != nil {
		t.Fatal(err)
	}
	if parse, _, _ := tv.SceneTitles(ctx, app.store.Catalog, series.ID, 1); !slices.Equal(parse, []string{"Upstream"}) {
		t.Fatalf("followed projection = %v", parse)
	}

	if ids, err := app.ListAnimeIDs(ctx, 900001); err != nil || len(ids) != 0 {
		t.Fatalf("anime ids = %v, %v", ids, err)
	}

	// MET-033: a dataset not confirmed for more than 7 days is stale; a
	// failing update is reported too.
	issues := func() []string {
		got, err := mappings.HealthCheck{Catalog: app.store.Catalog}.Run(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, issue := range got {
			out = append(out, issue.Code+" "+issue.Subject)
		}
		slices.Sort(out)
		return out
	}
	now := time.Now()
	for _, id := range []string{mappings.FribbDatasetID, mappings.XMLDatasetID, mappings.SceneDatasetID} {
		if err := app.store.Catalog.MappingDataset.UpdateOneID(id).SetFetchedAt(now.Add(-time.Hour)).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := issues(); len(got) != 0 {
		t.Fatalf("fresh issues = %v", got)
	}
	if err := app.store.Catalog.MappingDataset.UpdateOneID(mappings.FribbDatasetID).SetFetchedAt(now.Add(-8 * 24 * time.Hour)).
		Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := app.store.Catalog.MappingDataset.UpdateOneID(mappings.XMLDatasetID).SetLastError("GitHub API HTTP 403").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"mapping_dataset_failing anime_list_xml", "mapping_dataset_stale anime_lists_fribb"}
	if got := issues(); !slices.Equal(got, want) {
		t.Fatalf("issues = %v", got)
	}
	listedSets, _ := app.ListMappingDatasets(ctx)
	for _, d := range listedSets {
		if d.Stale != (d.Id == mappings.FribbDatasetID) {
			t.Fatalf("stale flag = %+v", d)
		}
	}
	// A disabled dataset raises nothing.
	fribbRow, _ := app.store.Catalog.MappingDataset.Get(ctx, mappings.FribbDatasetID)
	disabled := false
	if _, err := app.UpdateMappingDataset(ctx, mappings.FribbDatasetID, httpapi.NamingETag(fribbRow.Version),
		gen.MappingDatasetUpdate{Enabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if got := issues(); !slices.Equal(got, []string{"mapping_dataset_failing anime_list_xml"}) {
		t.Fatalf("after disable = %v", got)
	}
}
