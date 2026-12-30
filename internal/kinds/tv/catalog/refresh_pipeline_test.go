package catalog

import (
	"github.com/gpdl49/bonnyread/internal/domain/metadata/refresh"

	"context"
	"strconv"
	"testing"
	"time"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvassemble"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mappingdataset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/metadatarefresh"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

const day = 24 * time.Hour

// stores runs a test on SQLite and on PostgreSQL.
func stores(t *testing.T, test func(t *testing.T, db *store.Store)) {
	t.Run("sqlite", func(t *testing.T) {
		db, err := store.Open(t.Context(), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		test(t, db)
	})
	t.Run("postgres", func(t *testing.T) {
		db, err := store.OpenConfigured(t.Context(), t.TempDir(), store.PostgreSQL(storetest.PostgresDSN(t)), store.BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		test(t, db)
	})
}

func ref(kind metadata.EntityKind, id int64) metadata.Ref {
	return metadata.Ref{Source: tvdb.SourceID, Kind: kind, ID: strconv.FormatInt(id, 10)}
}

// snapshot is an invented two-season series.
func snapshot(id int64, status string) tvassemble.Snapshot {
	base := id * 100
	// The catalog refuses fetch times in the future, so dates follow the
	// real clock.
	today := time.Now().UTC()
	date := func(days int) string { return today.AddDate(0, 0, days).Format(time.DateOnly) }
	episode := func(n int64, season, number int, name, aired string) tvassemble.Episode {
		return tvassemble.Episode{Ref: ref(metadata.Episode, base+n), Name: name, SeasonNumber: season,
			EpisodeNumber: number, AirDate: ptr(aired), RuntimeMin: ptr(42)}
	}
	return tvassemble.Snapshot{
		Series: tvassemble.Series{Ref: ref(metadata.Series, id), Name: "Invented Series " + strconv.FormatInt(id, 10),
			Status: status, OriginalLanguage: "eng", Airing: &metadatarepo.TVDBAiring{OriginalCountry: "usa", AirsTime: "21:00"}},
		Seasons: []tvassemble.Season{
			{Ref: ref(metadata.Season, base+1), Number: 1, Episodes: []tvassemble.Episode{
				episode(11, 1, 1, "Pilot", date(-400)), episode(12, 1, 2, "Second Light", date(-393))}},
			{Ref: ref(metadata.Season, base+2), Number: 2, Episodes: []tvassemble.Episode{
				episode(21, 2, 1, "Return", date(-12))}},
		},
	}
}

type fakeAssembler struct {
	snapshots map[string]tvassemble.Snapshot
	err       error
	calls     int
}

func (f *fakeAssembler) Assemble(_ context.Context, series metadata.Ref) (tvassemble.Snapshot, error) {
	f.calls++
	if f.err != nil {
		return tvassemble.Snapshot{}, f.err
	}
	return f.snapshots[series.ID], nil
}

type fakeTMDb struct {
	byTVDB      map[string]int64
	finds       int
	fetches     int
	notModified bool
	fetchErr    error
	overview    string
	seenETag    string
}

func (f *fakeTMDb) Find(_ context.Context, source tmdb.ExternalSource, id string) ([]metadata.Candidate, error) {
	f.finds++
	if source != tmdb.TVDB {
		return nil, nil
	}
	if found, ok := f.byTVDB[id]; ok {
		return []metadata.Candidate{{Ref: metadata.Ref{Source: tmdb.SourceID, Kind: metadata.Series,
			ID: strconv.FormatInt(found, 10)}}}, nil
	}
	return nil, nil
}

func (f *fakeTMDb) Fetch(_ context.Context, target metadata.Ref, opts metadata.FetchOpts) (metadata.Doc, error) {
	f.fetches++
	f.seenETag = opts.ETag
	if f.fetchErr != nil {
		return nil, f.fetchErr
	}
	if f.notModified && opts.ETag != "" {
		return metadata.FetchResult{NotModified: true, Validators: opts.Validators}, nil
	}
	id, _ := strconv.ParseInt(target.ID, 10, 64)
	return metadata.FetchResult{Record: &tmdb.TV{ID: id, ExternalIDs: tmdb.ExternalIDs{IMDbID: f.overview}},
		Validators: metadata.Validators{ETag: `"v1"`}}, nil
}

func ingest(t *testing.T, db *store.Store, snap tvassemble.Snapshot) int64 {
	t.Helper()
	series, _, err := ingestAssembled(t.Context(), db, snap)
	if err != nil {
		t.Fatal(err)
	}
	return series.ID
}

func externalIDs(t *testing.T, db *store.Store, provider string) map[string]string {
	t.Helper()
	rows, err := db.Catalog.ExternalID.Query().Where(externalid.ProviderEQ(provider), externalid.StateEQ(externalid.StateActive)).All(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, row := range rows {
		out[row.Namespace+":"+strconv.FormatInt(*row.EntityID, 10)] = row.Value
	}
	return out
}

func TestTrackAndRefresh(t *testing.T) {
	stores(t, func(t *testing.T, db *store.Store) {
		ctx := t.Context()
		// The catalog takes fetch times between the series' creation and
		// the real clock, so the test clock reads the real one.
		tick := func() time.Time {
			time.Sleep(2 * time.Millisecond)
			return time.Now().UTC().Truncate(time.Millisecond)
		}
		snap := snapshot(101, "Continuing")
		seriesID := ingest(t, db, snap)
		// Anime ids: one AniDB id per season, one MAL id for the series.
		db.Catalog.MappingDataset.Create().SetID("invented-anime").SetFormat(mappingdataset.FormatAnimeListsFribb).
			SetPath("invented.json").SetRef("main").ExecX(ctx)
		for season, anidb := range map[int]int64{1: 9001, 2: 9002} {
			db.Catalog.AnimeIDMap.Create().SetDatasetID("invented-anime").SetTvdbID(101).SetTvdbSeason(season).
				SetAnidbID(anidb).SetMalID(7001).ExecX(ctx)
		}
		fakeTMDb := &fakeTMDb{byTVDB: map[string]int64{"101": 51}, overview: "First overview"}
		assembler := &fakeAssembler{snapshots: map[string]tvassemble.Snapshot{"101": snap}}
		clock := tick()
		now := clock
		tv := &refresh.TV{Store: db, Assembler: assembler, TMDb: fakeTMDb, Now: func() time.Time { return clock },
			Random: func() float64 { return 0.5 }}

		if err := tv.Track(ctx, seriesID, snap, 0); err != nil {
			t.Fatal(err)
		}
		if got := externalIDs(t, db, "tmdb"); got["tv:"+strconv.FormatInt(seriesID, 10)] != "51" {
			t.Fatalf("TMDb ids after ingest = %v", got)
		}
		if got := externalIDs(t, db, "mal"); len(got) != 1 || got["series:"+strconv.FormatInt(seriesID, 10)] != "7001" {
			t.Fatalf("MAL ids = %v", got)
		}
		if got := externalIDs(t, db, "anidb"); len(got) != 2 {
			t.Fatalf("AniDB ids = %v, want one per season", got)
		}
		root, err := metadatarepo.New(db).RefreshRoot(ctx, "tvdb", "series", "101")
		if err != nil {
			t.Fatal(err)
		}
		if root.Policy != metadatarefresh.PolicyTvContinuing || !root.NextDueAt.Equal(now.Add(day)) {
			t.Fatalf("root after ingest: policy %s, due %v", root.Policy, root.NextDueAt)
		}

		// Unchanged TVDB document: no catalog write; the TMDb document is
		// fetched into the cache with the 180-day expiry.
		before, err := db.TVSeriesByTVDBID(ctx, 101)
		if err != nil {
			t.Fatal(err)
		}
		clock = tick()
		result, err := tv.Refresh(ctx, root, applyTVSnapshot(db))
		if err != nil || result.Outcome != refresh.OutcomeUnchanged || result.TMDb != refresh.OutcomeApplied {
			t.Fatalf("refresh = %+v, %v", result, err)
		}
		after, _ := db.TVSeriesByTVDBID(ctx, 101)
		if !equalTimes(before.RefreshedAt, after.RefreshedAt) {
			t.Fatal("an unchanged document wrote to the catalog")
		}
		doc, err := metadatarepo.New(db).MetadataDoc(ctx, "tmdb", "series", "51")
		if err != nil || doc.HardExpiresAt == nil || !doc.HardExpiresAt.Equal(clock.Add(tmdb.HardMaxAge)) {
			t.Fatalf("TMDb doc = %+v, %v", doc, err)
		}
		root = result.Root
		if root.TermsDeadline == nil || !root.TermsDeadline.Equal(clock.Add(tmdb.HardMaxAge)) ||
			root.Priority != metadatarefresh.PriorityDue || root.Failures != 0 || root.EnqueuedAt != nil {
			t.Fatalf("root after refresh = %+v", root)
		}

		// A changed TVDB document is applied; TMDb answers 304.
		changed := snapshot(101, "Ended")
		changed.Seasons[1].Episodes[0].Name = "Return, Retitled"
		assembler.snapshots["101"] = changed
		fakeTMDb.notModified = true
		clock = tick()
		result, err = tv.Refresh(ctx, root, applyTVSnapshot(db))
		if err != nil || result.Outcome != refresh.OutcomeApplied || result.TMDb != refresh.OutcomeUnchanged || fakeTMDb.seenETag != `"v1"` {
			t.Fatalf("refresh = %+v, %v (etag %q)", result, err, fakeTMDb.seenETag)
		}
		episode, err := db.TVEpisodeByTVDBID(ctx, 10121)
		if err != nil || episode.Edges.Item.Title != "Return, Retitled" {
			t.Fatalf("episode after refresh = %+v, %v", episode, err)
		}
		if result.Root.Policy != metadatarefresh.PolicyTvEnded {
			t.Fatalf("policy = %s, want tv_ended", result.Root.Policy)
		}
		doc, _ = metadatarepo.New(db).MetadataDoc(ctx, "tmdb", "series", "51")
		if !doc.FetchedAt.Equal(clock) || !doc.HardExpiresAt.Equal(clock.Add(tmdb.HardMaxAge)) {
			t.Fatalf("304 did not move the TMDb clock: %+v", doc)
		}

		// A throttled fetch waits for the cooldown and counts a failure.
		assembler.err = &metadata.ThrottledError{RetryAfter: 10 * time.Minute}
		result, err = tv.Refresh(ctx, result.Root, applyTVSnapshot(db))
		if err != nil || result.Outcome != refresh.OutcomeThrottled || result.Root.Failures != 1 ||
			!result.Root.NextDueAt.Equal(clock.Add(10*time.Minute)) {
			t.Fatalf("throttled refresh = %+v, %v", result, err)
		}
		assembler.err = &metadata.AuthError{}
		result, _ = tv.Refresh(ctx, result.Root, applyTVSnapshot(db))
		if result.Outcome != refresh.OutcomeAuth || !result.Root.NextDueAt.Equal(clock.Add(6*time.Hour)) {
			t.Fatalf("auth failure = %+v", result)
		}
	})
}

func equalTimes(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// The planner's backfill gives every older series a root and the worker
// stores its TMDb id on first refresh (RDM-006.3, MET-102).
func TestBackfill(t *testing.T) {
	stores(t, func(t *testing.T, db *store.Store) {
		ctx := t.Context()
		now := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
		var ids []int64
		for _, id := range []int64{201, 202, 203} {
			ids = append(ids, ingest(t, db, snapshot(id, "Continuing")))
		}
		created, err := metadatarepo.New(db).EnsureTVRefreshRoots(ctx, now, day)
		if err != nil || created != 3 {
			t.Fatalf("created %d roots, %v", created, err)
		}
		if again, err := metadatarepo.New(db).EnsureTVRefreshRoots(ctx, now, day); err != nil || again != 0 {
			t.Fatalf("second backfill created %d, %v", again, err)
		}
		roots := db.Catalog.MetadataRefresh.Query().Order(ent.Asc(metadatarefresh.FieldID)).AllX(ctx)
		for i, root := range roots {
			if want := now.Add(day * time.Duration(i) / 3); !root.NextDueAt.Equal(want) {
				t.Errorf("root %d due %v, want %v", i, root.NextDueAt, want)
			}
		}
		snaps := map[string]tvassemble.Snapshot{}
		for _, id := range []int64{201, 202, 203} {
			snaps[strconv.FormatInt(id, 10)] = snapshot(id, "Continuing")
		}
		tv := &refresh.TV{Store: db, Assembler: &fakeAssembler{snapshots: snaps},
			TMDb: &fakeTMDb{byTVDB: map[string]int64{"201": 61, "202": 62}}, Now: func() time.Time { return now }}
		for _, root := range roots {
			if _, err := tv.Refresh(ctx, root, applyTVSnapshot(db)); err != nil {
				t.Fatal(err)
			}
		}
		got := externalIDs(t, db, "tmdb")
		if got["tv:"+strconv.FormatInt(ids[0], 10)] != "61" || got["tv:"+strconv.FormatInt(ids[1], 10)] != "62" || len(got) != 2 {
			t.Fatalf("TMDb ids = %v", got)
		}
	})
}

type fakeFeed struct {
	batches map[metadata.EntityKind][]metadata.Change
	err     error
	since   []time.Time
}

func (f *fakeFeed) Changes(_ context.Context, kind metadata.EntityKind, since time.Time) (metadata.ChangeBatch, error) {
	f.since = append(f.since, since)
	if f.err != nil {
		return metadata.ChangeBatch{}, f.err
	}
	return metadata.ChangeBatch{Changes: f.batches[kind]}, nil
}

func TestPlannerChangeFeeds(t *testing.T) {
	stores(t, func(t *testing.T, db *store.Store) {
		ctx := t.Context()
		now := time.Date(2030, 6, 1, 0, 0, 0, 0, time.UTC)
		later := now.Add(30 * day)
		for _, id := range []int64{301, 302, 303} {
			seriesID := ingest(t, db, snapshot(id, "Continuing"))
			if _, err := metadatarepo.New(db).EnsureRefreshRoot(ctx, metadatarepo.RefreshRootInput{Source: "tvdb", Kind: "series",
				ID: strconv.FormatInt(id, 10), EntityID: seriesID, Policy: "tv_continuing", NextDueAt: later}); err != nil {
				t.Fatal(err)
			}
			if id != 303 {
				if _, err := metadatarepo.New(db).LinkExternalID(ctx, seriesID, "tmdb", refresh.TMDbNamespace, strconv.FormatInt(id+1000, 10)); err != nil {
					t.Fatal(err)
				}
			}
		}
		// 302 succeeded an hour ago: the 6-hour floor holds its change.
		root302, _ := metadatarepo.New(db).RefreshRoot(ctx, "tvdb", "series", "302")
		db.Catalog.MetadataRefresh.UpdateOne(root302).SetLastSuccessAt(now.Add(-time.Hour)).ExecX(ctx)

		episode := ref(metadata.Series, 301)
		tvdbFeed := &fakeFeed{batches: map[metadata.EntityKind][]metadata.Change{
			metadata.Episode: {{Ref: ref(metadata.Episode, 30111), Series: &episode}},
			metadata.Series:  {{Ref: ref(metadata.Series, 302)}, {Ref: ref(metadata.Series, 999)}},
		}}
		tmdbFeed := &fakeFeed{}
		clock := now
		planner := &refresh.Planner{Store: db, PollEvery: 15 * time.Minute, Now: func() time.Time { return clock }, Feeds: []refresh.Feed{
			{Source: "tvdb", Feed: tvdbFeed, Kinds: []metadata.EntityKind{metadata.Series, metadata.Episode},
				Namespaces: []string{"series"}, Window: 90 * day},
			{Source: "tmdb", Feed: tmdbFeed, Kinds: []metadata.EntityKind{metadata.Series},
				Namespaces: []string{refresh.TMDbNamespace}, Window: 14 * day, Spread: true},
		}}
		// First poll: no cursor, nothing to catch up on.
		results := planner.Poll(ctx)
		if results[0].Outcome != "reset" || results[1].Outcome != "reset" || len(tvdbFeed.since) != 0 {
			t.Fatalf("first poll = %+v", results)
		}
		clock = now.Add(10 * time.Minute)
		if results := planner.Poll(ctx); results[0].Outcome != "skipped" {
			t.Fatalf("poll within refresh.PollEvery = %+v", results)
		}
		clock = now.Add(20 * time.Minute)
		results = planner.Poll(ctx)
		if results[0].Outcome != "ok" || results[0].Changes != 3 || results[0].Marked != 2 {
			t.Fatalf("TVDB poll = %+v", results[0])
		}
		if want := now.Add(-refresh.Overlap); !tvdbFeed.since[0].Equal(want) {
			t.Fatalf("poll started at %v, want cursor − 1 h = %v", tvdbFeed.since[0], want)
		}
		due := func(id string) *ent.MetadataRefresh {
			root, err := metadatarepo.New(db).RefreshRoot(ctx, "tvdb", "series", id)
			if err != nil {
				t.Fatal(err)
			}
			return root
		}
		if r := due("301"); r.Priority != metadatarefresh.PriorityChange || !r.NextDueAt.Equal(clock) {
			t.Fatalf("root 301 = %+v", r)
		}
		if r := due("302"); r.Priority != metadatarefresh.PriorityChange || !r.NextDueAt.Equal(now.Add(5*time.Hour)) {
			t.Fatalf("root 302 = %v %v, want due at last success + 6 h", r.Priority, r.NextDueAt)
		}
		if r := due("303"); r.Priority != metadatarefresh.PriorityDue || !r.NextDueAt.Equal(later) {
			t.Fatalf("root 303 changed: %+v", r)
		}
		state, _ := metadatarepo.New(db).ChangeFeed(ctx, "tvdb")
		if !state.Cursor.Equal(clock) {
			t.Fatalf("TVDB cursor = %v", state.Cursor)
		}

		// A failing feed keeps its cursor.
		tvdbFeed.err = &metadata.AuthError{}
		clock = now.Add(time.Hour)
		if results := planner.Poll(ctx); results[0].Outcome != "unavailable" {
			t.Fatalf("failing poll = %+v", results[0])
		}
		if state, _ := metadatarepo.New(db).ChangeFeed(ctx, "tvdb"); !state.Cursor.Equal(now.Add(20 * time.Minute)) {
			t.Fatalf("cursor moved on failure: %v", state.Cursor)
		}

		// TMDb cursor older than 14 days: no paging; every TMDb-dependent
		// root due over the next 24 h (MET-071).
		db.Catalog.MetadataRefresh.Update().SetNextDueAt(later).ExecX(ctx)
		clock = now.Add(20 * 24 * time.Hour)
		calls := len(tmdbFeed.since)
		results = planner.Poll(ctx)
		if results[1].Outcome != "spread" || results[1].Marked != 2 || len(tmdbFeed.since) != calls {
			t.Fatalf("expired TMDb poll = %+v", results[1])
		}
		for _, id := range []string{"301", "302"} {
			if r := due(id); r.NextDueAt.After(clock.Add(refresh.SpreadWindow)) {
				t.Fatalf("root %s due %v, beyond the spread", id, r.NextDueAt)
			}
		}
		if r := due("303"); !r.NextDueAt.Equal(later) {
			t.Fatalf("root without a TMDb id moved: %v", r.NextDueAt)
		}
	})
}

func TestClaimRespectsBudgetAndPriority(t *testing.T) {
	stores(t, func(t *testing.T, db *store.Store) {
		ctx := t.Context()
		now := time.Date(2030, 6, 1, 0, 0, 0, 0, time.UTC)
		for i, id := range []int64{401, 402, 403, 404} {
			seriesID := ingest(t, db, snapshot(id, "Continuing"))
			priority := "due"
			if id == 404 {
				priority = "change"
			}
			if _, err := metadatarepo.New(db).EnsureRefreshRoot(ctx, metadatarepo.RefreshRootInput{Source: "tvdb", Kind: "series",
				ID: strconv.FormatInt(id, 10), EntityID: seriesID, Policy: "tv_continuing",
				NextDueAt: now.Add(-time.Duration(4-i) * time.Minute), Priority: priority}); err != nil {
				t.Fatal(err)
			}
		}
		priorities := []string{"interactive", "change", "due", "background"}
		var enqueued []string
		enqueue := func(_ *store.Tx, root *ent.MetadataRefresh) error {
			enqueued = append(enqueued, root.RootID)
			return nil
		}
		claimed, err := metadatarepo.New(db).ClaimRefreshRoots(ctx, "tvdb", priorities, now, 2, 30*time.Minute, enqueue)
		if err != nil || len(claimed) != 2 || enqueued[0] != "404" || enqueued[1] != "401" {
			t.Fatalf("claimed %v, %v", enqueued, err)
		}
		if again, _ := metadatarepo.New(db).ClaimRefreshRoots(ctx, "tvdb", priorities, now, 2, 30*time.Minute, enqueue); len(again) != 0 {
			t.Fatalf("claimed %d past the budget", len(again))
		}
		if _, err := metadatarepo.New(db).FinishRefresh(ctx, claimed[0].ID, metadatarepo.RefreshOutcome{At: now, Success: true,
			NextDueAt: now.Add(24 * time.Hour)}); err != nil {
			t.Fatal(err)
		}
		if next, _ := metadatarepo.New(db).ClaimRefreshRoots(ctx, "tvdb", priorities, now, 2, 30*time.Minute, enqueue); len(next) != 1 ||
			next[0].RootID != "402" {
			t.Fatalf("claim after a finish = %v", next)
		}
		// A lost job frees its root after the lease.
		late := now.Add(31 * time.Minute)
		if lost, _ := metadatarepo.New(db).ClaimRefreshRoots(ctx, "tvdb", priorities, late, 10, 30*time.Minute, enqueue); len(lost) != 3 {
			t.Fatalf("claim after the lease = %d roots, want 3", len(lost))
		}
	})
}

func applyTVSnapshot(db *store.Store) func(context.Context, tvassemble.Snapshot, time.Time) (*ent.Entity, error) {
	return func(ctx context.Context, snapshot tvassemble.Snapshot, at time.Time) (*ent.Entity, error) {
		return refreshAssembled(ctx, db, snapshot, at)
	}
}
