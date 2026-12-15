package rank

import (
	"testing"
	"time"
)

func TestKeysInMovieOrder(t *testing.T) {
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	base := Release{ID: "b", PublishedAt: now.Add(-2 * time.Hour), Size: 4 << 30, Seeders: -1, Leechers: -1}
	build := func(r Release, quality, score int) Key { return Build(r, quality, 0, 1, score, now) }
	tests := []struct {
		name   string
		better Key
		worse  Key
		key    Name
	}{
		{"quality beats score", build(base, 3, 0), build(base, 2, 500), Quality},
		{"score", build(base, 2, 10), build(base, 2, 0), Score},
		{"preferred protocol", build(base, 2, 0), build(Release{ID: "a", Torrent: true, Seeders: 9}, 2, 0), Protocol},
		{"indexer priority, lower wins", build(Release{ID: "z", IndexerPriority: 1, Seeders: -1, Leechers: -1}, 2, 0),
			build(Release{ID: "a", IndexerPriority: 25, Seeders: -1, Leechers: -1}, 2, 0), IndexerPriority},
		{"torrent seeders", build(Release{ID: "z", Torrent: true, PreferTorrent: true, Seeders: 1000}, 2, 0),
			build(Release{ID: "a", Torrent: true, PreferTorrent: true, Seeders: 9}, 2, 0), Peers},
		{"usenet age", build(Release{ID: "z", PublishedAt: now.Add(-30 * time.Minute)}, 2, 0), build(base, 2, 0), Age},
		{"larger size", build(Release{ID: "z", PublishedAt: base.PublishedAt, Size: 8 << 30}, 2, 0), build(base, 2, 0), Size},
		{"release id tie-break", build(Release{ID: "a", PublishedAt: base.PublishedAt, Size: base.Size}, 2, 0), build(base, 2, 0), ReleaseID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, key := Compare(tt.better, tt.worse, MovieKeys)
			if c <= 0 || key != tt.key {
				t.Fatalf("Compare = %d %q, want > 0 %q", c, key, tt.key)
			}
			if c, _ := Compare(tt.worse, tt.better, MovieKeys); c >= 0 {
				t.Fatal("comparison is not antisymmetric")
			}
		})
	}
}

func TestAgeBuckets(t *testing.T) {
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		age  time.Duration
		want int
	}{{30 * time.Minute, 1000}, {20 * time.Hour, 100}, {6 * 24 * time.Hour, 10}, {100 * 24 * time.Hour, -2}} {
		if got := ageBucket(now.Add(-tt.age), now); got != tt.want {
			t.Errorf("age %v = %d, want %d", tt.age, got, tt.want)
		}
	}
}

func TestOrderNamesWinnerAndKey(t *testing.T) {
	keys := []Key{{QualityIndex: 1, ReleaseID: "low"}, {QualityIndex: 3, ReleaseID: "high"}, {QualityIndex: 3, Score: -5, ReleaseID: "high-bad"}}
	placements := Order(keys, MovieKeys)
	if placements[0].Index != 1 || placements[0].LostTo != "" {
		t.Fatalf("winner = %+v", placements[0])
	}
	if placements[1].Index != 2 || placements[1].Key != Score || placements[1].LostTo != "high" || placements[1].Rank != 2 {
		t.Fatalf("second = %+v", placements[1])
	}
	if placements[2].Index != 0 || placements[2].Key != Quality {
		t.Fatalf("third = %+v", placements[2])
	}
}
