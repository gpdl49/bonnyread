package catalog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type childVerdict struct {
	id       *ent.ExternalID
	redirect string
}

type TVChildVerdicts struct {
	prior   *localSeries
	changes []childVerdict
	// Wake redirects scheduling to the kept season and slot within the refresh.
	Wake func(context.Context, *store.Tx, int64) error
}

// PrepareTVChildVerdicts does all direct provider lookups on the read side.
// Incomplete snapshots and failed lookups cannot turn a missing child into a
// deletion. Episodes are processed before seasons so an empty season can go.
func PrepareTVChildVerdicts(ctx context.Context, db *store.Store, seriesID int64, input model.TVCatalogSeries, fetch metadata.Fetcher) (TVChildVerdicts, error) {
	var count int
	listed := map[string]map[string]bool{"episode": {}, "season": {}}
	for _, season := range input.Seasons {
		listed["season"][strconv.FormatInt(season.TVDBID, 10)] = true
		for _, ep := range season.Episodes {
			listed["episode"][strconv.FormatInt(ep.TVDBID, 10)] = true
			count++
		}
	}
	if count == 0 {
		return TVChildVerdicts{}, nil
	}
	var prior *localSeries
	err := db.Transact(ctx, func(tx *store.Tx) (err error) {
		prior, err = readFoldSeries(ctx, tx.Catalog, seriesID)
		return err
	})
	if err != nil {
		return TVChildVerdicts{}, err
	}
	result := TVChildVerdicts{prior: prior}
	for _, group := range []map[int64]*ent.ExternalID{prior.episodeIDs, prior.seasonIDs} {
		for _, id := range group {
			if listed[id.Namespace][id.Value] {
				continue
			}
			if id.State == externalid.StateDeleted {
				result.changes = append(result.changes, childVerdict{id: id})
				continue
			}
			source := metadata.Ref{Source: "tvdb", Kind: metadata.EntityKind(id.Namespace), ID: id.Value}
			_, lookup := fetch.Fetch(ctx, source, metadata.FetchOpts{})
			switch redirect, redirected := errors.AsType[*metadata.RedirectedError](lookup); {
			case errors.Is(lookup, metadata.ErrNotFound):
				result.changes = append(result.changes, childVerdict{id: id})
			case redirected && redirect.To.Source == source.Source && redirect.To.Kind == source.Kind && listed[id.Namespace][redirect.To.ID]:
				result.changes = append(result.changes, childVerdict{id: id, redirect: redirect.To.ID})
			case lookup == nil:
				// The child still exists. The list alone is no deletion verdict.
			default:
				return TVChildVerdicts{}, fmt.Errorf("could not confirm omitted TVDB %s %s: %w", id.Namespace, id.Value, lookup)
			}
		}
	}
	slices.SortStableFunc(result.changes, func(a, b childVerdict) int {
		if a.id.Namespace != b.id.Namespace {
			if a.id.Namespace == "episode" {
				return -1
			}
			return 1
		}
		if a.id.ID < b.id.ID {
			return -1
		}
		if a.id.ID > b.id.ID {
			return 1
		}
		return 0
	})
	return result, nil
}

func (verdicts TVChildVerdicts) apply(ctx context.Context, tx *store.Tx, retiredSeasons map[int64]int64, at time.Time) error {
	if len(verdicts.changes) == 0 {
		return nil
	}
	if err := verdicts.prior.unchanged(ctx, tx); err != nil {
		return err
	}
	var items, entities []int64
	if slices.ContainsFunc(verdicts.changes, func(change childVerdict) bool { return change.redirect != "" }) {
		// A pack snapshot can include an episode without holding a gain target
		// for it. Protect its journal even when that episode alone folds.
		entities = append(entities, verdicts.prior.series.ID)
	}
	for _, change := range verdicts.changes {
		add := func(id *ent.ExternalID) {
			if id.ItemID != nil {
				items = append(items, *id.ItemID)
			} else {
				entities = append(entities, *id.EntityID)
			}
		}
		add(change.id)
		if change.redirect != "" {
			target, err := metadatarepo.FindIdentity(ctx, tx.Catalog, "tvdb", change.id.Namespace, change.redirect)
			if err != nil {
				return err
			}
			if target != nil {
				add(target)
			}
		}
	}
	if err := importing.CheckCatalogueFold(ctx, tx, items, entities); err != nil {
		return err
	}
	for _, change := range verdicts.changes {
		if change.redirect == "" {
			if err := DeleteUpstreamTV(ctx, tx, change.id, at); err != nil {
				return err
			}
			continue
		}
		to, err := metadatarepo.FindIdentity(ctx, tx.Catalog, "tvdb", change.id.Namespace, change.redirect)
		if err != nil {
			return err
		}
		if to == nil || metadatarepo.OwnerID(to) == metadatarepo.OwnerID(change.id) {
			if err := metadatarepo.Rekey(ctx, tx, change.id, change.redirect, at); err != nil {
				return err
			}
			continue
		}
		if change.id.EntityID != nil {
			if err := verdicts.stageSeasonRedirect(ctx, tx, change.id, to, retiredSeasons, at); err != nil {
				return err
			}
			continue
		}
		if to.ItemID == nil || verdicts.prior.episodeIDs[*to.ItemID] == nil {
			return ErrTVFoldBlocked
		}
		from, kept := metadatarepo.OwnerID(change.id), metadatarepo.OwnerID(to)
		source, err := tx.Catalog.Item.Get(ctx, from)
		if err != nil {
			return err
		}
		target, err := tx.Catalog.Item.Get(ctx, kept)
		if err != nil {
			return err
		}
		if source.CreatedAt.Before(target.CreatedAt) || source.CreatedAt.Equal(target.CreatedAt) && source.ID < target.ID {
			from, kept = kept, from
		}
		if err := metadatarepo.FoldEpisode(ctx, tx, from, kept, at); err != nil {
			return err
		}
		if err := promoteTVID(ctx, tx, "episode", change.redirect, kept, at); err != nil {
			return err
		}
	}
	return nil
}

func (verdicts TVChildVerdicts) stageSeasonRedirect(ctx context.Context, tx *store.Tx, from, to *ent.ExternalID, retired map[int64]int64, at time.Time) error {
	old := verdicts.prior.rows.SeasonByRow[*from.EntityID]
	kept := verdicts.prior.rows.SeasonByRow[*to.EntityID]
	if old == nil || kept == nil {
		return ErrTVFoldBlocked
	}
	if old.CreatedAt.Before(kept.CreatedAt) || old.CreatedAt.Equal(kept.CreatedAt) && old.ID < kept.ID {
		old, kept = kept, old
	}
	if err := metadatarepo.FoldEntityRows(ctx, tx, old.ID, kept.ID, at); err != nil {
		return err
	}
	if err := tx.Catalog.Entity.UpdateOneID(old.ID).SetCatalogState("tombstoned").Exec(ctx); err != nil {
		return err
	}
	retired[old.ID] = kept.ID
	return promoteTVID(ctx, tx, "season", to.Value, kept.ID, at)
}

func finishSeasonRedirects(ctx context.Context, tx *store.Tx, retired map[int64]int64) error {
	for old, replacement := range retired {
		for retired[replacement] != 0 {
			replacement = retired[replacement]
		}
		season, err := tx.Catalog.Entity.Get(ctx, replacement)
		if err != nil {
			return err
		}
		rows, err := tx.Catalog.Item.Query().Where(item.ContainerIDEQ(old)).WithEpisodeInfo().All(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			info := row.Edges.EpisodeInfo
			if err := positionTVEpisode(ctx, tx, row, season, info.EpisodeNumber, "", info.ProviderDeleted); err != nil {
				if ent.IsConstraintError(err) {
					return ErrTVFoldBlocked
				}
				return err
			}
		}
		if err := tx.Catalog.Entity.DeleteOneID(old).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}
