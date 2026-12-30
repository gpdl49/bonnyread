package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
)

func TestIndexerPolicyAndTVCapsSettings(t *testing.T) {
	app := openIndexerTestApp(t)
	ctx := t.Context()
	var calls atomic.Int32
	tracker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("t") != "caps" {
			t.Error("expected capabilities request")
		}
		fmt.Fprintf(w, `<caps><limits max="%d"/></caps>`, calls.Add(1))
	}))
	defer tracker.Close()
	const clientID = "synthetic-torrent-client"
	if err := app.store.Catalog.TorrentClient.Create().SetID(clientID).
		SetURL("http://127.0.0.1:1").SetMode("cookie").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	ratio, seconds, pack, seeders := 1.5, int64(120), int64(300), 10
	prefer, reject := true, false
	created, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{
		Name: "Synthetic Torznab", BaseUrl: tracker.URL, Driver: "torznab",
		TorrentPolicy: nullable.NewNullableWithValue(gen.IndexerTorrentPolicy{
			SeedRatio: &ratio, SeedSeconds: &seconds, PackSeedSeconds: &pack, MinSeeders: &seeders,
			PreferMagnet: &prefer, RejectBlockedExtensions: &reject,
		}),
		DownloadClientHint: nullable.NewNullableWithValue(clientID),
	})
	if err != nil || created.TvCategories == nil || !slices.Equal(*created.TvCategories, []int{5000}) {
		t.Fatalf("create with default TV categories = %+v, %v", created, err)
	}
	id := created.Id.String()
	tested, tag, err := app.TestIndexer(ctx, id)
	if err != nil || tested.Capabilities == nil || tested.Capabilities.MaxPage != 1 {
		t.Fatalf("test indexer: %v, %v", tested.Capabilities, err)
	}
	tvCats := []int{5999}
	tvParams := []gen.IndexerSearchParametersTv{"q", "season", "ep"}
	patched, _, err := app.UpdateIndexer(ctx, id, tag, gen.IndexerUpdate{
		TvCategories: &tvCats, SearchParameters: &gen.IndexerSearchParameters{Tv: &tvParams},
	})
	if err != nil || patched.Capabilities != nil || patched.TvCategories == nil || !slices.Equal(*patched.TvCategories, tvCats) ||
		patched.SearchParameters == nil || patched.SearchParameters.Tv == nil || !slices.Equal(*patched.SearchParameters.Tv, tvParams) {
		t.Fatalf("patch settings: %+v, %v", patched, err)
	}
	row, err := app.managed.GetIndexer(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if hints := acquisition.SeedPolicy(row); hints == nil || *hints.MinSeeders != seeders ||
		!*hints.PreferMagnet || *hints.RejectBlockedExt || acquisition.ClientHint(row) != clientID {
		t.Fatal("omitting hints did not retain them")
	}
	caps, err := app.managed.IndexerCaps(ctx, row, "interactive", false)
	if err != nil || caps.MaxPage != 2 {
		t.Fatalf("settings edit did not require caps refresh: %+v, %v", caps, err)
	}
	attrs := map[string]string{"minimumratio": "2", "minimumseedtime": "180"}
	for _, scenario := range []struct {
		pack    bool
		seconds int64
	}{{false, 180}, {true, 300}} {
		seed := acquisition.EffectiveSeedPolicy(row, attrs, scenario.pack)
		if seed == nil || *seed.MinRatio != 2 || *seed.MinSeconds != scenario.seconds {
			t.Fatalf("effective minimum for pack=%t: %+v", scenario.pack, seed)
		}
	}
	_, beforeDelete, err := app.GetIndexer(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.store.Catalog.TorrentClient.DeleteOneID(clientID).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	got, afterDelete, err := app.GetIndexer(ctx, id)
	if err != nil || got.DownloadClientHint.IsSpecified() || beforeDelete == afterDelete {
		t.Fatalf("deleting the torrent client did not clear the hint and change the ETag: %v", err)
	}
	negative := -1.0
	if _, _, err := app.UpdateIndexer(ctx, id, afterDelete, gen.IndexerUpdate{
		TorrentPolicy: nullable.NewNullableWithValue(gen.IndexerTorrentPolicy{SeedRatio: &negative}),
	}); err == nil {
		t.Fatal("accepted a negative seed ratio")
	}
	empty := []int{}
	cleared, _, err := app.UpdateIndexer(ctx, id, afterDelete, gen.IndexerUpdate{
		TorrentPolicy: nullable.NewNullNullable[gen.IndexerTorrentPolicy](),
		TvCategories:  &empty,
	})
	if err != nil || cleared.TorrentPolicy.IsSpecified() || cleared.TvCategories == nil || len(*cleared.TvCategories) != 0 {
		t.Fatalf("clear policy and disable TV scope: %+v, %v", cleared, err)
	}
}
