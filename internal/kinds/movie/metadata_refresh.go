package movie

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/refresh"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/metadatadoc"
)

type MetadataRefresh struct {
	Store            *store.Store
	Source           metadata.Fetcher
	Now              func() time.Time
	Random           func() float64
	WakeAvailability func(context.Context, *store.Tx, int64) error
}

// RefreshMovie is the interactive entry point for a single library movie.
// The HTTP caller is responsible for authorizing mutations to the title.
func (worker MetadataRefresh) RefreshMovie(ctx context.Context, itemID int64) (refresh.Result, error) {
	id, err := catalog.MovieMetadataID(ctx, worker.Store, itemID)
	if err != nil {
		return refresh.Result{}, err
	}
	repo := metadatarepo.New(worker.Store)
	_, err = repo.EnsureRefreshRoot(ctx, metadatarepo.RefreshRootInput{Source: string(tmdb.SourceID),
		Kind: string(metadata.Movie), ID: id.Value, ItemID: itemID, Policy: string(refresh.Movie), NextDueAt: worker.Now()})
	if err != nil {
		return refresh.Result{}, err
	}
	root, err := repo.RefreshRoot(ctx, string(tmdb.SourceID), string(metadata.Movie), id.Value)
	if err != nil {
		return refresh.Result{}, err
	}
	return worker.ApplyMetadataRoot(metadata.WithLane(ctx, metadata.LaneInteractive), root)
}

func (worker MetadataRefresh) ApplyMetadataRoot(ctx context.Context, root *ent.MetadataRefresh) (refresh.Result, error) {
	if root.RootSource != string(tmdb.SourceID) || root.RootKind != string(metadata.Movie) || root.ItemID == nil {
		return refresh.Result{}, fmt.Errorf("refresh root %d is not a TMDb movie", root.ID)
	}
	now := worker.Now().UTC().Truncate(time.Microsecond)
	ref := metadata.Ref{Source: tmdb.SourceID, Kind: metadata.Movie, ID: root.RootID}
	repo := metadatarepo.New(worker.Store)
	prior, err := repo.MetadataDoc(ctx, string(ref.Source), string(ref.Kind), ref.ID)
	if err != nil && !ent.IsNotFound(err) {
		return refresh.Result{}, err
	}
	var opts metadata.FetchOpts
	if prior != nil && prior.PurgedAt == nil && prior.Status == metadatadoc.StatusOk {
		if prior.Etag != nil {
			opts.Validators.ETag = *prior.Etag
		}
		if prior.LastModified != nil {
			opts.Validators.LastModified = *prior.LastModified
		}
	}
	fetched, err := worker.Source.Fetch(ctx, ref, opts)
	input := metadatarepo.MetadataDocInput{Source: string(ref.Source), Kind: string(ref.Kind), SourceID: ref.ID,
		FetchedAt: now, HardMaxAge: tmdb.HardMaxAge}
	if redirect, ok := errors.AsType[*metadata.RedirectedError](err); ok &&
		redirect.To.Source == ref.Source && redirect.To.Kind == ref.Kind && redirect.To.ID != ref.ID {
		target, targetErr := worker.confirmedMovieTarget(ctx, ref, redirect.To)
		if targetErr != nil {
			return worker.failed(ctx, root, now, targetErr)
		}
		err := worker.Store.Transact(ctx, func(tx *store.Tx) error {
			from, err := metadatarepo.RefreshIdentity(ctx, tx, root, now)
			if err != nil {
				return err
			}
			return catalog.MergeMovie(ctx, tx, from, target, now)
		})
		if errors.Is(err, metadatarepo.ErrIdentityChanged) {
			return refresh.Result{Outcome: refresh.OutcomeStale}, nil
		}
		if errors.Is(err, importing.ErrCatalogueFoldBusy) {
			return worker.failed(ctx, root, now, err)
		}
		return refresh.Result{Outcome: refresh.OutcomeApplied}, err
	}
	if errors.Is(err, metadata.ErrNotFound) {
		_, saved, saveErr := catalog.ApplyMovieMetadata(ctx, worker.Store, root, nil, input, nil,
			metadatarepo.RefreshOutcome{At: now, NextDueAt: now.Add(refresh.MovieInterval(nil, now))}, nil)
		return refresh.Result{Outcome: refresh.OutcomeNotFound, Err: err, Root: saved}, saveErr
	}
	if err != nil {
		return worker.failed(ctx, root, now, err)
	}
	result, ok := fetched.(metadata.FetchResult)
	if !ok {
		return worker.failed(ctx, root, now, errors.New("TMDb returned no fetch result"))
	}
	var record *tmdb.Movie
	var revalidated *ent.MetadataDoc
	var releases []time.Time
	if result.NotModified && prior != nil {
		var previous tmdb.Movie
		if err := json.Unmarshal(prior.Doc, &previous); err != nil {
			return worker.failed(ctx, root, now, err)
		}
		releases = movieReleaseDates(&previous)
		revalidated = prior
	} else {
		record, ok = result.Record.(*tmdb.Movie)
		if !ok || record == nil || strings.TrimSpace(record.Title) == "" {
			return worker.failed(ctx, root, now, errors.New("TMDb returned no movie title"))
		}
		input.Doc, err = json.Marshal(record)
		if err != nil {
			return worker.failed(ctx, root, now, err)
		}
		hash := sha256.Sum256(input.Doc)
		input.Hash = hash[:]
		input.ETag, input.LastModified = result.Validators.ETag, result.Validators.LastModified
		releases = movieReleaseDates(record)
	}
	deadline := now.Add(tmdb.HardMaxAge)
	random := worker.Random
	if random == nil {
		random = rand.Float64
	}
	due := refresh.NextDue(refresh.MovieInterval(releases, now), now, &deadline, random)
	changed, saved, err := catalog.ApplyMovieMetadata(ctx, worker.Store, root, record, input, revalidated,
		metadatarepo.RefreshOutcome{At: now, Success: true, NextDueAt: due}, worker.WakeAvailability)
	if errors.Is(err, catalog.ErrMovieRevalidationStale) {
		return worker.failed(ctx, root, now, err)
	}
	outcome := refresh.OutcomeUnchanged
	switch {
	case err != nil:
		outcome = refresh.OutcomeError
	case saved == nil:
		outcome = refresh.OutcomeStale
	case changed:
		outcome = refresh.OutcomeApplied
	}
	return refresh.Result{Outcome: outcome, Root: saved}, err
}

func (worker MetadataRefresh) failed(ctx context.Context, root *ent.MetadataRefresh, at time.Time, cause error) (refresh.Result, error) {
	outcome := refresh.Classify(cause)
	wait := refresh.Backoff(root.Failures + 1)
	if throttle, ok := errors.AsType[*metadata.ThrottledError](cause); ok {
		wait = max(time.Minute, throttle.RetryAfter)
	}
	if outcome == refresh.OutcomeAuth {
		wait = time.Minute // the credential gate holds scheduling until recovery
	}
	var saved *ent.MetadataRefresh
	err := worker.Store.Transact(ctx, func(tx *store.Tx) error {
		current, err := tx.Catalog.MetadataRefresh.Get(ctx, root.ID)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if current.LastAttemptAt != nil && !current.LastAttemptAt.Before(at) {
			return nil
		}
		saved, err = metadatarepo.FinishRefresh(ctx, tx.Catalog, root.ID, metadatarepo.RefreshOutcome{At: at, NextDueAt: at.Add(wait)})
		return err
	})
	return refresh.Result{Outcome: outcome, Err: cause, Root: saved}, err
}

func movieReleaseDates(record *tmdb.Movie) []time.Time {
	dates := make([]time.Time, 0, 1)
	if release, err := time.Parse(time.DateOnly, record.ReleaseDate); err == nil {
		dates = append(dates, release)
	}
	for _, country := range record.ReleaseDates.Results {
		for _, release := range country.ReleaseDates {
			if date, err := time.Parse(time.RFC3339, release.ReleaseDate); err == nil {
				dates = append(dates, date)
			} else if date, err := time.Parse(time.DateOnly, release.ReleaseDate); err == nil {
				dates = append(dates, date)
			}
		}
	}
	return dates
}

func (worker MetadataRefresh) confirmedMovieTarget(ctx context.Context, from, to metadata.Ref) (string, error) {
	seen := map[string]bool{from.ID: true}
	for len(seen) < 20 && to.Source == from.Source && to.Kind == from.Kind && to.ID != "" && !seen[to.ID] {
		seen[to.ID] = true
		doc, err := worker.Source.Fetch(ctx, to, metadata.FetchOpts{})
		if redirect, ok := errors.AsType[*metadata.RedirectedError](err); ok {
			to = redirect.To
			continue
		}
		if err != nil {
			return "", fmt.Errorf("could not confirm the TMDb merge target: %v", err)
		}
		result, _ := doc.(metadata.FetchResult)
		movie, _ := result.Record.(*tmdb.Movie)
		if movie == nil || strings.TrimSpace(movie.Title) == "" {
			return "", metadata.ErrRelinkTarget
		}
		return to.ID, nil
	}
	return "", errors.New("invalid TMDb merge chain")
}

func (worker MetadataRefresh) RelinkMetadata(ctx context.Context, request metadata.RelinkRequest) (metadata.RelinkImpact, error) {
	ctx = metadata.WithLane(ctx, metadata.LaneInteractive)
	if err := request.Validate(); err != nil {
		return metadata.RelinkImpact{}, err
	}
	c := worker.Store.Catalog
	from, err := metadatarepo.FindIdentity(ctx, c, "tmdb", "movie", request.From)
	if err != nil {
		return metadata.RelinkImpact{}, err
	}
	if from == nil || from.State != "deleted" {
		return metadata.RelinkImpact{}, metadata.ErrRelinkSource
	}
	to, err := metadatarepo.FindIdentity(ctx, c, "tmdb", "movie", request.To)
	if err != nil {
		return metadata.RelinkImpact{}, err
	}
	if to != nil && to.State != "active" && *to.ItemID != *from.ItemID {
		return metadata.RelinkImpact{}, metadata.ErrRelinkTarget
	}
	row, err := c.Item.Get(ctx, *from.ItemID)
	if err != nil {
		return metadata.RelinkImpact{}, err
	}
	doc, err := worker.Source.Fetch(ctx, metadata.Ref{Source: "tmdb", Kind: metadata.Movie, ID: request.To}, metadata.FetchOpts{})
	fetched, _ := doc.(metadata.FetchResult)
	record, ok := fetched.Record.(*tmdb.Movie)
	if err != nil || !ok || record == nil || strings.TrimSpace(record.Title) == "" {
		return metadata.RelinkImpact{}, metadata.ErrRelinkTarget
	}
	impact := metadata.RelinkImpact{From: request.From, To: request.To, FromTitle: row.Title,
		ToTitle: record.Title, Fold: to != nil && *to.ItemID != *from.ItemID, Episodes: []metadata.RelinkEpisode{}}
	impact.Seal()
	if request.Preview == "" {
		return impact, nil
	}
	if impact.Preview != request.Preview {
		return metadata.RelinkImpact{}, metadata.ErrRelinkPreview
	}
	err = worker.Store.Transact(ctx, func(tx *store.Tx) error {
		if err := metadatarepo.CheckIdentity(ctx, tx, from); err != nil {
			return err
		}
		if to != nil {
			if err := metadatarepo.CheckIdentity(ctx, tx, to); err != nil {
				return err
			}
		} else if known, err := metadatarepo.FindIdentity(ctx, tx.Catalog, "tmdb", "movie", request.To); err != nil || known != nil {
			if err != nil {
				return err
			}
			return metadatarepo.ErrIdentityChanged
		}
		now := worker.Now().UTC()
		if err := catalog.MergeMovie(ctx, tx, from, request.To, now); err != nil {
			return err
		}
		return metadatarepo.IdentityIssue(ctx, tx, metadatarepo.RemovedUpstream, metadatarepo.IdentitySubject(from), nil, now)
	})
	impact.Applied = err == nil
	return impact, err
}
