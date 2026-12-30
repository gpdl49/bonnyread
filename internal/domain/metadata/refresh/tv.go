package refresh

import (
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/mappings"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvassemble"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
)

// TMDbNamespace is the ExternalID namespace of TMDb series ids, TMDb's own
// type name, as "movie" is for movies.
const TMDbNamespace = "tv"

// Assembler builds a TV snapshot from the structure authority.
type Assembler interface {
	Assemble(ctx context.Context, series metadata.Ref) (tvassemble.Snapshot, error)
}

// TMDbSeries is what the refresh needs from the TMDb client.
type TMDbSeries interface {
	Find(ctx context.Context, source tmdb.ExternalSource, externalID string) ([]metadata.Candidate, error)
	Fetch(ctx context.Context, target metadata.Ref, opts metadata.FetchOpts) (metadata.Doc, error)
}

// TV refreshes TVDB series roots (MET-075). It also keeps each series'
// TMDb id, TMDb document and anime ids current.
type TV struct {
	Store     *store.Store
	Assembler Assembler
	// TMDb is optional; without it the TMDb part is skipped.
	TMDb      TMDbSeries
	Now       func() time.Time
	Random    func() float64
	Reconcile func(context.Context, *ent.MetadataRefresh, tvassemble.Snapshot, time.Time, error) (bool, Result, error)
}

func (t *TV) now() time.Time {
	if t.Now != nil {
		return t.Now().UTC()
	}
	return time.Now().UTC()
}

func (t *TV) random() float64 {
	if t.Random != nil {
		return t.Random()
	}
	return rand.Float64()
}

// Outcome names what a refresh did, for metrics and logs.
type Outcome string

const (
	OutcomeApplied   Outcome = "applied"   // the document changed and was applied
	OutcomeUnchanged Outcome = "unchanged" // equal hash: only fetched_at moved
	OutcomeStale     Outcome = "stale"     // a newer snapshot was applied meanwhile
	OutcomeThrottled Outcome = "throttled"
	OutcomeAuth      Outcome = "auth_failed"
	OutcomeNotFound  Outcome = "not_found"
	OutcomeConflict  Outcome = "conflict"
	OutcomeError     Outcome = "error"
)

// Result is one refresh.
type Result struct {
	Outcome Outcome
	// TMDb is the outcome of the TMDb part; empty when it did not run.
	TMDb Outcome
	Err  error
	Root *ent.MetadataRefresh
}

// SnapshotDoc is the normalised TVDB document of a snapshot and its hash.
// The IMDb link from TMDb resolution is not part of the TVDB document.
func SnapshotDoc(snapshot tvassemble.Snapshot) (json.RawMessage, []byte, error) {
	snapshot.Series.IMDbID = ""
	doc, err := json.Marshal(snapshot)
	if err != nil {
		return nil, nil, err
	}
	sum := sha256.Sum256(doc)
	return doc, sum[:], nil
}

// Facts reads the policy inputs from a snapshot.
func Facts(snapshot tvassemble.Snapshot, now time.Time) TVFacts {
	facts := TVFacts{Ended: strings.EqualFold(snapshot.Series.Status, "ended")}
	today := now.UTC().Format(time.DateOnly)
	for _, season := range snapshot.Seasons {
		for _, episode := range season.Episodes {
			if episode.AirDate == nil || *episode.AirDate > today {
				continue
			}
			aired, err := time.Parse(time.DateOnly, *episode.AirDate)
			if err != nil {
				continue
			}
			if facts.LastAired == nil || aired.After(*facts.LastAired) {
				facts.LastAired = &aired
			}
			if season.Number > 0 && PendingTitle(episode.Name) {
				facts.PendingTitle = true
			}
		}
	}
	return facts
}

// Track records a series just added to the catalog: its TVDB document, its
// TMDb id (tmdbID, else a TMDb lookup by TVDB id), its anime ids and its
// refresh root. Every step is best effort; the first refresh repeats what
// failed.
func (t *TV) Track(ctx context.Context, seriesID int64, snapshot tvassemble.Snapshot, tmdbID int64) error {
	tvdbID, err := strconv.ParseInt(snapshot.Series.Ref.ID, 10, 64)
	if snapshot.Series.Ref.Source != tvdb.SourceID || err != nil || tvdbID <= 0 {
		return errors.New("track requires a TVDB series snapshot")
	}
	now := t.now()
	var errs []error
	doc, hash, err := SnapshotDoc(snapshot)
	if err == nil {
		err = metadatarepo.New(t.Store).PutMetadataDoc(ctx, metadatarepo.MetadataDocInput{Source: string(tvdb.SourceID), Kind: "series",
			SourceID: snapshot.Series.Ref.ID, Doc: doc, Hash: hash, FetchedAt: now})
	}
	errs = append(errs, err)
	if tmdbID > 0 {
		_, err = metadatarepo.New(t.Store).LinkExternalID(ctx, seriesID, string(tmdb.SourceID), TMDbNamespace, strconv.FormatInt(tmdbID, 10))
		errs = append(errs, err)
	} else if _, err := t.tmdbID(ctx, seriesID, tvdbID); err != nil {
		errs = append(errs, err)
	}
	errs = append(errs, t.animeIDs(ctx, seriesID, tvdbID))
	facts := Facts(snapshot, now)
	_, err = metadatarepo.New(t.Store).EnsureRefreshRoot(ctx, metadatarepo.RefreshRootInput{Source: string(tvdb.SourceID), Kind: "series",
		ID: snapshot.Series.Ref.ID, EntityID: seriesID, Policy: string(TVPolicy(facts)),
		NextDueAt: NextDue(TVInterval(facts, now), now, nil, t.random)})
	errs = append(errs, err)
	return errors.Join(errs...)
}

// Refresh refreshes one TVDB series root and records the outcome on it. Only
// a failure to record the outcome is returned as an error; the result
// carries the refresh's own error.
func (t *TV) Refresh(ctx context.Context, root *ent.MetadataRefresh, apply func(context.Context, tvassemble.Snapshot, time.Time) (*ent.Entity, error)) (Result, error) {
	if root.RootSource != string(tvdb.SourceID) || root.RootKind != "series" || root.EntityID == nil {
		return Result{}, fmt.Errorf("refresh root %d is not a TVDB series", root.ID)
	}
	tvdbID, err := strconv.ParseInt(root.RootID, 10, 64)
	if err != nil || tvdbID <= 0 {
		return Result{}, fmt.Errorf("refresh root %d has an invalid TVDB id", root.ID)
	}
	seriesID := *root.EntityID
	started := t.now()
	ref := metadata.Ref{Source: tvdb.SourceID, Kind: metadata.Series, ID: root.RootID}
	snapshot, err := t.Assembler.Assemble(ctx, ref)
	if t.Reconcile != nil {
		if err == nil {
			foundEpisodes := false
			for _, season := range snapshot.Seasons {
				foundEpisodes = foundEpisodes || len(season.Episodes) != 0
			}
			if !foundEpisodes {
				return t.failed(ctx, root, started, errors.New("TVDB returned no episodes for an existing series"))
			}
		}
		handled, result, reconcileErr := t.Reconcile(ctx, root, snapshot, started, err)
		if handled {
			return result, reconcileErr
		}
		if reconcileErr != nil {
			return t.failed(ctx, root, started, reconcileErr)
		}
	}

	if err != nil {
		return t.failed(ctx, root, started, err)
	}
	result := Result{Outcome: OutcomeApplied}
	doc, hash, err := SnapshotDoc(snapshot)
	if err != nil {
		return t.failed(ctx, root, started, err)
	}
	stored, err := metadatarepo.New(t.Store).MetadataDoc(ctx, string(tvdb.SourceID), "series", root.RootID)
	if err != nil && !ent.IsNotFound(err) {
		return t.failed(ctx, root, started, err)
	}
	if stored != nil && stored.PurgedAt == nil && bytes.Equal(stored.DocHash, hash) {
		// Equal hash: no library writes, only fetched_at (MET-075).
		result.Outcome = OutcomeUnchanged
		err = metadatarepo.New(t.Store).TouchMetadataDoc(ctx, string(tvdb.SourceID), "series", root.RootID, started, 0, true)
	} else {
		_, err = apply(ctx, snapshot, started)
		switch {
		case errors.Is(err, model.ErrTVRefreshStale):
			result.Outcome, err = OutcomeStale, nil
		case err == nil:
			err = metadatarepo.New(t.Store).PutMetadataDoc(ctx, metadatarepo.MetadataDocInput{Source: string(tvdb.SourceID), Kind: "series",
				SourceID: root.RootID, Doc: doc, Hash: hash, FetchedAt: started})
		}
	}
	if err != nil {
		return t.failed(ctx, root, started, err)
	}
	result.TMDb = t.tmdbDoc(ctx, seriesID, tvdbID)
	if err := t.animeIDs(ctx, seriesID, tvdbID); err != nil {
		slog.WarnContext(ctx, "could not copy anime ids onto a series", "series", seriesID, "error", err)
	}
	facts := Facts(snapshot, started)
	result.Root, err = metadatarepo.New(t.Store).FinishRefresh(ctx, root.ID, metadatarepo.RefreshOutcome{At: started, Success: true,
		Policy: string(TVPolicy(facts)), NextDueAt: NextDue(TVInterval(facts, started), started, root.TermsDeadline, t.random)})
	return result, err
}

// failed records a failed refresh. A throttle waits for the cooldown, an
// auth failure waits six hours without a retry loop (MET-091), and other
// errors back off.
func (t *TV) failed(ctx context.Context, root *ent.MetadataRefresh, at time.Time, cause error) (Result, error) {
	result := Result{Outcome: Classify(cause), Err: cause}
	wait := Backoff(root.Failures + 1)
	switch result.Outcome {
	case OutcomeThrottled:
		throttle, _ := errors.AsType[*metadata.ThrottledError](cause)
		wait = max(throttle.RetryAfter, time.Minute)
	case OutcomeAuth:
		wait = 6 * time.Hour
	case OutcomeConflict:
		wait = day
	}
	var err error
	result.Root, err = metadatarepo.New(t.Store).FinishRefresh(ctx, root.ID, metadatarepo.RefreshOutcome{At: at, NextDueAt: at.Add(wait)})
	return result, err
}

// Classify maps an error to an outcome.
func Classify(err error) Outcome {
	if _, ok := errors.AsType[*metadata.ThrottledError](err); ok {
		return OutcomeThrottled
	}
	if _, ok := errors.AsType[*metadata.AuthError](err); ok {
		return OutcomeAuth
	}
	switch {
	case errors.Is(err, metadata.ErrNotFound):
		return OutcomeNotFound
	case errors.Is(err, model.ErrTVRefreshConflict):
		return OutcomeConflict
	}
	return OutcomeError
}

// tmdbID returns the series' TMDb id, looking it up by TVDB id and storing it
// when the series has none (the backfill of series added before ingest
// stored it). Zero means TMDb knows no single series for the TVDB id.
func (t *TV) tmdbID(ctx context.Context, seriesID, tvdbID int64) (int64, error) {
	value, err := metadatarepo.New(t.Store).SeriesExternalID(ctx, seriesID, string(tmdb.SourceID), TMDbNamespace)
	if err != nil || value != "" {
		id, _ := strconv.ParseInt(value, 10, 64)
		return id, err
	}
	if t.TMDb == nil {
		return 0, nil
	}
	candidates, err := t.TMDb.Find(ctx, tmdb.TVDB, strconv.FormatInt(tvdbID, 10))
	if err != nil {
		return 0, err
	}
	var found []string
	for _, candidate := range candidates {
		if candidate.Ref.Kind == metadata.Series && !slices.Contains(found, candidate.Ref.ID) {
			found = append(found, candidate.Ref.ID)
		}
	}
	if len(found) != 1 {
		return 0, nil
	}
	linked, err := metadatarepo.New(t.Store).LinkExternalID(ctx, seriesID, string(tmdb.SourceID), TMDbNamespace, found[0])
	if err != nil || !linked {
		return 0, err
	}
	return strconv.ParseInt(found[0], 10, 64)
}

// tmdbDoc refreshes the series' TMDb document in metadata_doc (MET-063,
// MET-068). A failure does not fail the TVDB refresh: the terms deadline
// pulls the root in before the document expires (MET-065).
func (t *TV) tmdbDoc(ctx context.Context, seriesID, tvdbID int64) Outcome {
	if t.TMDb == nil {
		return ""
	}
	outcome, err := t.syncTMDbDoc(ctx, seriesID, tvdbID)
	if err != nil {
		slog.WarnContext(ctx, "TMDb part of a series refresh failed", "series", seriesID, "error", err)
		return Classify(err)
	}
	return outcome
}

func (t *TV) syncTMDbDoc(ctx context.Context, seriesID, tvdbID int64) (Outcome, error) {
	id, err := t.tmdbID(ctx, seriesID, tvdbID)
	if err != nil || id == 0 {
		return OutcomeNotFound, err
	}
	key := strconv.FormatInt(id, 10)
	stored, err := metadatarepo.New(t.Store).MetadataDoc(ctx, string(tmdb.SourceID), "series", key)
	if err != nil && !ent.IsNotFound(err) {
		return "", err
	}
	var opts metadata.FetchOpts
	if stored != nil && stored.PurgedAt == nil {
		opts.Validators = metadata.Validators{ETag: deref(stored.Etag), LastModified: deref(stored.LastModified)}
	}
	fetchedAt := t.now()
	doc, err := t.TMDb.Fetch(ctx, metadata.Ref{Source: tmdb.SourceID, Kind: metadata.Series, ID: key}, opts)
	if err != nil {
		return "", err
	}
	result, ok := doc.(metadata.FetchResult)
	if !ok {
		return "", errors.New("TMDb returned no fetch result")
	}
	if result.NotModified {
		// TMDb itself answered the conditional request (MET-068).
		return OutcomeUnchanged, metadatarepo.New(t.Store).TouchMetadataDoc(ctx, string(tmdb.SourceID), "series", key, fetchedAt, tmdb.HardMaxAge, true)
	}
	record, ok := result.Record.(*tmdb.TV)
	if !ok || record == nil {
		return "", errors.New("TMDb returned a different record type")
	}
	body, err := json.Marshal(record)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	if stored != nil && stored.PurgedAt == nil && bytes.Equal(stored.DocHash, sum[:]) {
		return OutcomeUnchanged, metadatarepo.New(t.Store).TouchMetadataDoc(ctx, string(tmdb.SourceID), "series", key, fetchedAt, tmdb.HardMaxAge, true)
	}
	return OutcomeApplied, metadatarepo.New(t.Store).PutMetadataDoc(ctx, metadatarepo.MetadataDocInput{Source: string(tmdb.SourceID), Kind: "series",
		SourceID: key, Doc: body, Hash: sum[:], FetchedAt: fetchedAt, HardMaxAge: tmdb.HardMaxAge,
		ETag: result.ETag, LastModified: result.LastModified})
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// animeIDs copies the series' AniDB, MyAnimeList and AniList ids from the
// enabled mapping datasets (MET-027). An id that is the same for every
// mapped season goes on the series (namespace "series"); otherwise each
// season with a single id gets it (namespace "season"). Ids the datasets no
// longer list are removed.
func (t *TV) animeIDs(ctx context.Context, seriesID, tvdbID int64) error {
	rows, err := mappings.AnimeIDs(ctx, t.Store.Catalog, tvdbID)
	if err != nil {
		return err
	}
	seasons, err := t.Store.Catalog.Entity.Query().Where(entity.ParentIDEQ(seriesID), entity.KindEQ(entity.KindSeason)).All(ctx)
	if err != nil {
		return err
	}
	seasonEntity := map[int]int64{}
	for _, season := range seasons {
		if season.Number != nil {
			seasonEntity[*season.Number] = season.ID
		}
	}
	return replaceAnimeIDs(ctx, t.Store, seriesID, seasonEntity, rows)
}

func replaceAnimeIDs(ctx context.Context, db *store.Store, seriesID int64, seasonEntity map[int]int64, rows []*ent.AnimeIDMap) error {
	var ids []metadatarepo.AnimeExternalID
	for _, provider := range metadatarepo.AnimeProviders {
		value := func(row *ent.AnimeIDMap) *int64 {
			switch provider {
			case "anidb":
				return row.AnidbID
			case "mal":
				return row.MalID
			}
			return row.AnilistID
		}
		var all []int64
		bySeason := map[int][]int64{}
		for _, row := range rows {
			v := value(row)
			if v == nil {
				continue
			}
			if !slices.Contains(all, *v) {
				all = append(all, *v)
			}
			if row.TvdbSeason != nil && !slices.Contains(bySeason[*row.TvdbSeason], *v) {
				bySeason[*row.TvdbSeason] = append(bySeason[*row.TvdbSeason], *v)
			}
		}
		if len(all) == 1 {
			ids = append(ids, metadatarepo.AnimeExternalID{EntityID: seriesID, Provider: provider, Namespace: "series",
				Value: strconv.FormatInt(all[0], 10)})
			continue
		}
		used := map[int64]int{}
		for _, values := range bySeason {
			for _, v := range values {
				used[v]++
			}
		}
		numbers := make([]int, 0, len(bySeason))
		for number := range bySeason {
			numbers = append(numbers, number)
		}
		slices.Sort(numbers)
		for _, number := range numbers {
			values := bySeason[number]
			entityID, ok := seasonEntity[number]
			// One id per season, not shared with another season.
			if !ok || len(values) != 1 || used[values[0]] != 1 {
				continue
			}
			ids = append(ids, metadatarepo.AnimeExternalID{EntityID: entityID, Provider: provider, Namespace: "season",
				Value: strconv.FormatInt(values[0], 10)})
		}
	}
	_, _, err := metadatarepo.New(db).ReplaceAnimeIDs(ctx, seriesID, ids)
	return err
}
