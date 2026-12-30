package tmdb_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

type coverRecorder struct {
	paths []string
	err   error
}

func (r *coverRecorder) EvictTMDbImages(_ context.Context, paths []string) error {
	r.paths = append(r.paths, paths...)
	return r.err
}

func TestTMDbTermsSweep(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC)
	for id, fetched := range map[string]time.Time{"1": now.Add(-tmdb.HardMaxAge - time.Hour), "2": now.Add(-time.Hour)} {
		if err := metadatarepo.New(db).PutMetadataDoc(ctx, metadatarepo.MetadataDocInput{Source: "tmdb", Kind: "movie", SourceID: id,
			Doc:       json.RawMessage(`{"id":` + id + `,"title":"Invented","overview":"Invented","poster_path":"/p` + id + `.jpg"}`),
			FetchedAt: fetched, HardMaxAge: tmdb.HardMaxAge}); err != nil {
			t.Fatal(err)
		}
	}
	covers := &coverRecorder{}
	result, err := tmdb.TMDbTermsSweep(ctx, db, covers, now)
	if err != nil || result.Deleted != 1 {
		t.Fatalf("sweep = %+v, %v", result, err)
	}
	if !slices.Equal(covers.paths, []string{"/p1.jpg"}) {
		t.Errorf("evicted = %v", covers.paths)
	}
	doc, err := metadatarepo.New(db).MetadataDoc(ctx, "tmdb", "movie", "1")
	if err != nil || strings.Contains(string(doc.Doc), "overview") || !strings.Contains(string(doc.Doc), `"title":"Invented"`) {
		t.Errorf("purged doc = %s, %v", doc.Doc, err)
	}
	if doc, _ := metadatarepo.New(db).MetadataDoc(ctx, "tmdb", "movie", "2"); doc.PurgedAt != nil {
		t.Error("a document inside its 180 days was purged")
	}

	// An eviction failure is reported; the purge itself stays.
	if err := metadatarepo.New(db).PutMetadataDoc(ctx, metadatarepo.MetadataDocInput{Source: "tmdb", Kind: "movie", SourceID: "3",
		Doc: json.RawMessage(`{"id":3,"poster_path":"/p3.jpg"}`), FetchedAt: now.Add(-tmdb.HardMaxAge - time.Hour),
		HardMaxAge: tmdb.HardMaxAge}); err != nil {
		t.Fatal(err)
	}
	failing := &coverRecorder{err: errors.New("cache unavailable")}
	if result, err := tmdb.TMDbTermsSweep(ctx, db, failing, now); err == nil || result.Deleted != 1 {
		t.Errorf("sweep with failing eviction = %+v, %v", result, err)
	}
	failing.err = nil
	failing.paths = nil
	if result, err := tmdb.TMDbTermsSweep(ctx, db, failing, now); err != nil || result.Deleted != 0 || !slices.Equal(failing.paths, []string{"/p3.jpg"}) {
		t.Errorf("repeat sweep = %+v, %v", result, err)
	}
}
