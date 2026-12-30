package importing

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/importing/metadatawriter"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
)

type SidecarKind interface {
	SidecarSubject(context.Context, *ent.Client, *ent.CatalogFile, []*ent.Item) (SidecarSubject, bool, error)
}

type SidecarSubjects struct {
	movie, tv SidecarKind
}

func NewSidecarSubjects(movie, tv SidecarKind) SidecarSubjects {
	return SidecarSubjects{movie: movie, tv: tv}
}

// Load reads the ids, titles and dates of the file's movie or episodes.
func (s SidecarSubjects) Load(ctx context.Context, catalog *ent.Client, file *ent.CatalogFile) (SidecarSubject, bool, error) {
	var none SidecarSubject
	links, err := catalog.CatalogFileLink.Query().Where(catalogfilelink.FileIDEQ(file.ID)).
		WithItemSlot(func(query *ent.ItemSlotQuery) {
			query.WithItem(func(query *ent.ItemQuery) { query.WithEpisodeInfo() })
		}).All(ctx)
	if err != nil || len(links) == 0 {
		return none, false, err
	}
	items := make([]*ent.Item, len(links))
	for i, link := range links {
		items[i] = link.Edges.ItemSlot.Edges.Item
	}
	switch items[0].Kind {
	case item.KindMovie:
		return s.movie.SidecarSubject(ctx, catalog, file, items)
	case item.KindEpisode:
		return s.tv.SidecarSubject(ctx, catalog, file, items)
	default:
		return none, false, nil
	}
}

func SidecarItem(ctx context.Context, catalog *ent.Client, kind metadatawriter.ItemType, node *ent.Item) (metadatawriter.Item, error) {
	ids, err := SidecarExternalIDs(ctx, catalog, externalid.ItemIDEQ(node.ID))
	if err != nil {
		return metadatawriter.Item{}, err
	}
	out := metadatawriter.Item{Type: kind, Title: node.Title, IDs: ids}
	if node.ReleaseAt != nil {
		out.Year = node.ReleaseAt.UTC().Year()
		// A year or month precision has no day to report.
		if node.ReleasePrecision == item.ReleasePrecisionDay || node.ReleasePrecision == item.ReleasePrecisionInstant {
			out.Date = node.ReleaseAt.UTC().Format(time.DateOnly)
		}
	}
	return out, nil
}

func SidecarExternalIDs(ctx context.Context, catalog *ent.Client, owner predicate.ExternalID) (metadatawriter.IDs, error) {
	var ids metadatawriter.IDs
	rows, err := catalog.ExternalID.Query().Where(externalid.StateEQ(externalid.StateActive), owner).All(ctx)
	for _, row := range rows {
		switch row.Provider {
		case "tmdb":
			ids.TMDB = row.Value
		case "tvdb":
			ids.TVDB = row.Value
		case "imdb":
			ids.IMDB = row.Value
		}
	}
	return ids, err
}
