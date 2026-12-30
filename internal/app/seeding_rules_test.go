package app

import (
	"context"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/torrentclient"
)

func seedingRule(id string, priority int, action gen.SeedingRuleAction) gen.SeedingRule {
	return gen.SeedingRule{Id: id, Name: id, Enabled: true, Priority: priority, UnlinkedMode: "provenance", WhenUnlinked: "keep",
		UnregisteredAfterSeconds: 3600, Action: action, MaxRatio: nullable.NewNullNullable[float64](),
		MaxSeedSeconds: nullable.NewNullNullable[int64](), MaxInactiveSeconds: nullable.NewNullNullable[int64](),
		MinSeeders: nullable.NewNullNullable[int64]()}
}

func setSeedingRules(t *testing.T, s *seedingHarness, rules ...gen.SeedingRule) {
	t.Helper()
	if _, err := s.app.ReplaceSeedingRules(s.ctx, gen.SeedingRules{Items: rules}); err != nil {
		t.Fatal(err)
	}
}

func TestSeedingRulesSettings(t *testing.T) {
	app := openIndexerTestApp(t)
	ctx := t.Context()
	private := gen.SeedingRuleScopePrivacyPrivate
	rule := seedingRule("private-tv", 1, gen.SeedingRuleActionStop)
	rule.MaxRatio = nullable.NewNullableWithValue(2.5)
	rule.Scope = gen.SeedingRuleScope{Privacy: &private, MediaKinds: &[]string{"tv"}}
	saved, err := app.ReplaceSeedingRules(ctx, gen.SeedingRules{Items: []gen.SeedingRule{rule, seedingRule("all", 2, gen.SeedingRuleActionRemove)}})
	if err != nil || len(saved.Items) != 2 || saved.Items[0].MaxRatio.MustGet() != 2.5 || *saved.Items[0].Scope.Privacy != private ||
		(*saved.Items[0].Scope.MediaKinds)[0] != "tv" || saved.Items[1].Id != "all" {
		t.Fatalf("saved = %+v %v", saved, err)
	}
	for name, bad := range map[string]gen.SeedingRule{
		"bad id": seedingRule("Bad ID", 0, gen.SeedingRuleActionRemove),
		"bad mode": func() gen.SeedingRule {
			r := seedingRule("x", 0, gen.SeedingRuleActionRemove)
			r.UnlinkedMode = "inode"
			return r
		}(),
		"bad when": func() gen.SeedingRule {
			r := seedingRule("x", 0, gen.SeedingRuleActionRemove)
			r.WhenUnlinked = "never"
			return r
		}(),
		"negative": func() gen.SeedingRule {
			r := seedingRule("x", 0, gen.SeedingRuleActionRemove)
			r.MinSeedSeconds = -1
			return r
		}(),
		"no expiry": func() gen.SeedingRule {
			r := seedingRule("x", 0, gen.SeedingRuleActionRemove)
			r.UnregisteredAfterSeconds = 0
			return r
		}(),
	} {
		if _, err := app.ReplaceSeedingRules(ctx, gen.SeedingRules{Items: []gen.SeedingRule{bad}}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	dup := seedingRule("dup", 0, gen.SeedingRuleActionRemove)
	if _, err := app.ReplaceSeedingRules(ctx, gen.SeedingRules{Items: []gen.SeedingRule{dup, dup}}); err == nil {
		t.Error("duplicate ids accepted")
	}
	if got, err := app.GetSeedingRules(ctx); err != nil || len(got.Items) != 2 {
		t.Fatalf("rules after rejected writes = %+v %v", got, err)
	}
}

// A matching rule with a stop action stops the torrent at its goal and the
// manager lets it go (DLD-098).
func TestSeedingRuleStopsAtGoal(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		s := newSeedingHarnessOn(t, db, map[string]string{"minimumratio": "1", "minimumseedtime": "0"}, boolPointer(false), nil)
		rule := seedingRule("stop-at-two", 1, gen.SeedingRuleActionStop)
		rule.MaxRatio = nullable.NewNullableWithValue(2.0)
		setSeedingRules(t, s, rule)
		s.importAndSeed()
		if row := s.seedTo(1.5, 60); row.Retention != download.RetentionSeeding {
			t.Fatalf("acted before the rule's goal: %+v", row)
		}
		s.fake.SetSeeding(2, 120)
		row := s.waitFor(func(row *ent.Download) bool { return row.Retention != download.RetentionSeeding })
		if stops, _, _, _ := s.fake.Actions(); row.Retention != download.RetentionStopped || stops != 1 || !s.fake.Present() {
			t.Fatalf("stop = %s stops=%d present=%v", row.Retention, stops, s.fake.Present())
		}
	})
}

// A public torrent whose library file was deleted is removed at once under
// when_unlinked=remove_now, before its obligation, and the unlinked time is
// recorded (DLD-096, DLD-097, DLD-098).
func TestSeedingRuleRemovesUnlinkedPublicTorrent(t *testing.T) {
	s := newSeedingHarness(t, map[string]string{"minimumratio": "5", "minimumseedtime": "9999999"}, boolPointer(false),
		func(update *ent.TorrentClientUpdateOne) { update.SetRemoval(torrentclient.RemovalRemoveData) })
	rule := seedingRule("unlinked", 1, gen.SeedingRuleActionRemoveData)
	rule.WhenUnlinked = "remove_now"
	setSeedingRules(t, s, rule)
	s.importAndSeed()
	if row := s.seedTo(0.1, 60); row.Retention != download.RetentionSeeding || row.UnlinkedAt != nil {
		t.Fatalf("linked torrent acted on: %+v", row)
	}
	// The library file is deleted (file.deleted): its catalog row goes.
	if _, err := s.app.store.Catalog.CatalogFile.Delete().Where(catalogfile.DownloadIDEQ(s.id)).Exec(s.ctx); err != nil {
		t.Fatal(err)
	}
	row := s.waitFor(func(row *ent.Download) bool { return row.Retention == download.RetentionRemoved })
	if row.UnlinkedAt == nil || row.Removal == nil || *row.Removal != download.RemovalRemoveData || s.fake.Present() {
		t.Fatalf("unlinked removal = %+v", row)
	}
}

type listOnly struct{ torrents []qbittorrent.Torrent }

func (l listOnly) Version(context.Context) (string, error)                     { return "5.0", nil }
func (l listOnly) EnsureCategory(context.Context, string) error                { return nil }
func (l listOnly) Add(context.Context, qbittorrent.AddRequest) (string, error) { return "", nil }
func (l listOnly) List(context.Context, string, string) ([]qbittorrent.Torrent, error) {
	return l.torrents, nil
}
func (l listOnly) FreeSpace(context.Context) (qbittorrent.Space, error) {
	return qbittorrent.Space{}, nil
}
func (l listOnly) Remove(context.Context, string, bool) error { return nil }

// Another torrent whose content path overlaps the payload blocks data
// removal (DLD-100).
func TestCrossSeededOverlap(t *testing.T) {
	own := "0123456789012345678901234567890123456789"
	other := "abcdefabcdefabcdefabcdefabcdefabcdefabcd"
	adapter := func(paths ...string) dlclient.TorrentAdapter {
		torrents := []qbittorrent.Torrent{{Hash: own, ContentPath: "/data/movies/a/Movie"}}
		for _, path := range paths {
			torrents = append(torrents, qbittorrent.Torrent{Hash: other, ContentPath: path})
		}
		return dlclient.TorrentAdapter{Transport: listOnly{torrents}, Kind: dlclient.QBittorrent, Root: "/data", Category: "movies"}
	}
	for _, tc := range []struct {
		paths []string
		want  bool
	}{
		{nil, false},
		{[]string{"/data/cross/Movie"}, false},
		{[]string{"/data/movies/a/Movie"}, true},
		{[]string{"/data/movies/a/Movie/Movie.mkv"}, true},
		{[]string{"/data/movies/a"}, true},
	} {
		got, err := downloads.CrossSeeded(t.Context(), adapter(tc.paths...), own, "/data/movies/a/Movie")
		if err != nil || got != tc.want {
			t.Errorf("%v: crossSeeded = %v %v, want %v", tc.paths, got, err, tc.want)
		}
	}
}
