package repo

import (
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/xem"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
)

type SceneMappingSource interface {
	EpisodeMappings(context.Context, int64) (xem.Mappings, error)
}

var ErrStaleSceneMapping = errors.New("canonical TV catalog changed during scene lookup")

type episodePosition struct{ season, episode int }

func position(n xem.Numbering) episodePosition { return episodePosition{n.Season, n.Episode} }

type sceneTarget struct {
	itemID, tvdbID int64
	absolute       int
	sceneSeason    *int
	sceneEpisode   *int
	sceneAbsolute  *int
	unverified     bool
}

func (t sceneTarget) equal(other sceneTarget) bool {
	return t.itemID == other.itemID && t.tvdbID == other.tvdbID && t.absolute == other.absolute &&
		equalPtr(t.sceneSeason, other.sceneSeason) && equalPtr(t.sceneEpisode, other.sceneEpisode) &&
		equalPtr(t.sceneAbsolute, other.sceneAbsolute) && t.unverified == other.unverified
}

type sceneSnapshot struct {
	seriesID  int64
	refreshed *time.Time
	episodes  map[episodePosition]sceneTarget
}

func readSceneSnapshot(ctx context.Context, tx *store.Tx, tvdbID int64) (sceneSnapshot, error) {
	var result sceneSnapshot
	series, err := tx.Catalog.ExternalID.Query().Where(externalid.And(externalid.ProviderEQ("tvdb"), externalid.NamespaceEQ("series"), externalid.ValueEQ(strconv.FormatInt(tvdbID, 10))), externalid.StateEQ(externalid.StateActive)).
		QueryEntity().Where(entity.KindEQ(entity.KindSeries), entity.CatalogStateEQ(entity.CatalogStateComplete)).Only(ctx)
	if err != nil {
		return result, err
	}
	rows, err := catalogrow.ReadTVRefreshSnapshot(ctx, tx.Catalog, series)
	if err != nil {
		return result, err
	}
	episodes := rows.EpisodeByID
	result = sceneSnapshot{series.ID, series.RefreshedAt, make(map[episodePosition]sceneTarget, len(episodes))}
	for id, node := range episodes {
		info := node.Edges.EpisodeInfo
		target := sceneTarget{
			itemID: info.ID, tvdbID: id,
			sceneSeason: info.SceneSeason, sceneEpisode: info.SceneEpisode, sceneAbsolute: info.SceneAbsolute,
			unverified: info.UnverifiedScene,
		}
		if info.AbsoluteNumber != nil {
			target.absolute = *info.AbsoluteNumber
		}
		key := episodePosition{info.SeasonNumber, info.EpisodeNumber}
		if _, exists := result.episodes[key]; exists {
			return result, fmt.Errorf("duplicate catalog episode position %v", key)
		}
		result.episodes[key] = target
	}
	return result, nil
}

// ApplyXEMMappings fetches outside the transaction and binds the result to the
// same catalog generation, TVDB episode identities and default-order positions.
// A concurrent scene update also invalidates the lookup.
// Ambiguous links are returned in provider order for a future multi-link model.
// Unlisted episodes keep their scene fields, including extrapolated values.
func (repo *Repository) ApplyXEMMappings(ctx context.Context, tvdbID int64, source SceneMappingSource) (xem.Mappings, error) {
	var before sceneSnapshot
	if err := repo.db.Transact(ctx, func(tx *store.Tx) (err error) {
		before, err = readSceneSnapshot(ctx, tx, tvdbID)
		return err
	}); err != nil {
		return nil, err
	}
	links, err := source.EpisodeMappings(ctx, tvdbID)
	if err != nil {
		return nil, err
	}
	if len(links) == 0 {
		return nil, xem.ErrNoMapping
	}

	accepted, ambiguous, err := before.classify(links)
	if err != nil {
		return nil, err
	}
	err = repo.db.Transact(ctx, func(tx *store.Tx) error {
		current, err := readSceneSnapshot(ctx, tx, tvdbID)
		if ent.IsNotFound(err) {
			return ErrStaleSceneMapping
		}
		if err != nil {
			return err
		}
		if current.seriesID != before.seriesID || !sameInstant(current.refreshed, before.refreshed) ||
			!maps.EqualFunc(current.episodes, before.episodes, sceneTarget.equal) {
			return ErrStaleSceneMapping
		}

		for _, link := range accepted {
			key, s := position(link.Canonical), link.Scene
			update := tx.Catalog.EpisodeInfo.UpdateOneID(current.episodes[key].itemID).SetUnverifiedScene(false)
			if s.Episode > 0 {
				update.SetSceneSeason(s.Season).SetSceneEpisode(s.Episode)
			} else {
				update.ClearSceneSeason().ClearSceneEpisode()
			}
			if s.Absolute > 0 {
				update.SetSceneAbsolute(s.Absolute)
			} else {
				update.ClearSceneAbsolute()
			}
			if err := update.Exec(ctx); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ambiguous, nil
}

func (snapshot sceneSnapshot) classify(links xem.Mappings) (accepted, ambiguous xem.Mappings, err error) {
	// Count distinct links on both sides, including absolute-only collisions.
	var unique xem.Mappings
	seen := map[xem.Mapping]bool{}
	canonical := map[episodePosition]int{}
	scene := map[episodePosition]int{}
	absolute := map[int]int{}
	for _, link := range links {
		c, s := link.Canonical, link.Scene
		key := position(c)
		target, ok := snapshot.episodes[key]
		if !ok || c.Season < 0 || c.Episode <= 0 || c.Absolute < 0 || (c.Absolute > 0 && c.Absolute != target.absolute) ||
			s.Season < 0 || s.Episode < 0 || s.Absolute < 0 || (s.Episode == 0 && (s.Season != 0 || s.Absolute == 0)) {
			return nil, nil, fmt.Errorf("%w: incompatible episode link %+v", xem.ErrInvalidResponse, link)
		}
		// The optional canonical absolute is a cross-check, not an identity.
		identity := link
		identity.Canonical.Absolute = 0
		if seen[identity] {
			continue
		}
		seen[identity] = true
		unique = append(unique, link)
		canonical[key]++
		if s.Episode > 0 {
			scene[position(s)]++
		}
		if s.Absolute > 0 {
			absolute[s.Absolute]++
		}
	}
	for _, link := range unique {
		key, s := position(link.Canonical), link.Scene
		if canonical[key] > 1 || scene[position(s)] > 1 || absolute[s.Absolute] > 1 {
			ambiguous = append(ambiguous, link)
			continue
		}
		accepted = append(accepted, link)
	}
	return accepted, ambiguous, nil
}

func sameInstant(a, b *time.Time) bool {
	return a == b || a != nil && b != nil && a.Equal(*b)
}

func equalPtr[T comparable](a, b *T) bool {
	return a == b || a != nil && b != nil && *a == *b
}
