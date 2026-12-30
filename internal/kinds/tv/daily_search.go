package tv

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
)

func dailySearchIDs(ctx context.Context, catalog *ent.Client, seriesID int64) (map[string]string, error) {
	rows, err := catalog.ExternalID.Query().Where(externalid.EntityIDEQ(seriesID), externalid.StateEQ(externalid.StateActive),
		externalid.ProviderIn("imdb", "tvmaze", "tmdb"), externalid.NamespaceIn("series", "tv")).All(ctx)
	if err != nil {
		return nil, err
	}
	ids := map[string]string{}
	conflicting := map[string]bool{}
	for _, row := range rows {
		id := releaseparser.NormalizeExternalID(row.Provider, row.Value)
		if id == "" {
			continue
		}
		if prior := ids[row.Provider]; prior != "" && prior != id {
			conflicting[row.Provider] = true
		}
		ids[row.Provider] = id
	}
	for provider := range conflicting {
		delete(ids, provider)
	}
	return ids, nil
}

func dailyEpisodeQueries(episode acquisition.TVEpisode, ids map[string]string, row *ent.Indexer, caps acquisition.Caps, categories []int) []url.Values {
	date, err := time.Parse(time.DateOnly, episode.AirDate)
	if err != nil {
		return nil
	}
	params := caps.Modes["tv"]
	if override, ok := row.SearchParameters["tv"]; ok {
		params = override
	}
	// BTN maps the date pair to its native date criterion. Other native
	// drivers advertise numeric episode or season filters only.
	structured := slices.Contains(params, "season") && slices.Contains(params, "ep") &&
		(row.Driver != indexer.DriverNative || row.DefinitionID == "broadcasthenet")
	var queries []url.Values
	if structured {
		cats := make([]string, len(categories))
		for i, category := range categories {
			cats[i] = strconv.Itoa(category)
		}
		for _, provider := range []string{"tvdb", "imdb", "tvmaze", "tmdb"} {
			key := provider + "id"
			if !slices.Contains(params, key) {
				continue
			}
			id := ids[provider]
			if provider == "tvdb" && episode.TVDBID > 0 {
				id = strconv.FormatInt(episode.TVDBID, 10)
			}
			if id == "" {
				continue
			}
			if provider == "imdb" {
				id = strings.TrimPrefix(id, "tt")
			}
			query := url.Values{"t": {"tvsearch"}, "season": {date.Format("2006")}, "ep": {date.Format("01/02")}, key: {id}}
			if len(cats) != 0 {
				query.Set("cat", strings.Join(cats, ","))
			}
			queries = append(queries, query)
		}
	}
	episode.TVDBID = 0 // Reuse the interactive title and alias fallback.
	return append(queries, acquisition.TVEpisodeQueries(episode, caps, row.SearchParameters, categories)...)
}
