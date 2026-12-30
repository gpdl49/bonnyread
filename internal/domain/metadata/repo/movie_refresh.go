package repo

import (
	"context"
	"slices"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/metadatadoc"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/metadatarefresh"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

// LibraryMovieIDs selects active TMDb identities attached to a library title.
func LibraryMovieIDs() predicate.ExternalID {
	return externalid.And(externalid.ProviderEQ("tmdb"), externalid.NamespaceEQ("movie"),
		externalid.StateEQ(externalid.StateActive), func(s *sql.Selector) {
			titles := sql.Table(title.Table)
			s.Where(sql.Exists(sql.Select(titles.C(title.FieldID)).From(titles).
				Where(sql.And(sql.ColumnsEQ(titles.C(title.FieldItemID), s.C(externalid.FieldItemID)),
					sql.EQ(titles.C(title.FieldKind), title.KindMovie)))))
		})
}

// EnsureMovieRefreshRoots backfills movies whose IDs have never been scheduled.
func (repo *Repository) EnsureMovieRefreshRoots(ctx context.Context, now time.Time, spread time.Duration) (int, error) {
	ids, err := repo.db.Catalog.ExternalID.Query().Where(LibraryMovieIDs(), func(s *sql.Selector) {
		roots := sql.Table(metadatarefresh.Table)
		s.Where(sql.NotExists(sql.Select(roots.C(metadatarefresh.FieldID)).From(roots).Where(sql.And(
			sql.EQ(roots.C(metadatarefresh.FieldRootSource), "tmdb"),
			sql.EQ(roots.C(metadatarefresh.FieldRootKind), "movie"),
			sql.ColumnsEQ(roots.C(metadatarefresh.FieldRootID), s.C(externalid.FieldValue))))))
	}).Order(ent.Asc(externalid.FieldID)).All(ctx)
	if err != nil {
		return 0, err
	}
	created := 0
	for i, id := range ids {
		ok, err := repo.EnsureRefreshRoot(ctx, RefreshRootInput{Source: "tmdb", Kind: "movie", ID: id.Value,
			ItemID: *id.ItemID, Policy: "movie", NextDueAt: now.Add(spread * time.Duration(i) / time.Duration(len(ids)))})
		if err != nil {
			return created, err
		}
		if ok {
			created++
		}
	}
	return created, nil
}

// MarkMovieRefreshDue intersects the change pages with active library IDs.
func (repo *Repository) MarkMovieRefreshDue(ctx context.Context, values []string, now time.Time) (int, error) {
	marked := 0
	for chunk := range slices.Chunk(values, inChunk) {
		n, err := repo.db.Catalog.MetadataRefresh.Update().Where(
			metadatarefresh.RootSourceEQ("tmdb"), metadatarefresh.RootKindEQ("movie"),
			metadatarefresh.RootIDIn(chunk...), metadatarefresh.PriorityNEQ(metadatarefresh.PriorityInteractive),
			func(s *sql.Selector) {
				ids := sql.Table(externalid.Table)
				q := sql.Select(ids.C(externalid.FieldID)).From(ids)
				LibraryMovieIDs()(q)
				q.Where(sql.And(sql.ColumnsEQ(ids.C(externalid.FieldItemID), s.C(metadatarefresh.FieldItemID)),
					sql.ColumnsEQ(ids.C(externalid.FieldValue), s.C(metadatarefresh.FieldRootID))))
				s.Where(sql.Exists(q))
			},
			metadatarefresh.Or(metadatarefresh.NextDueAtIsNil(), metadatarefresh.NextDueAtGT(now)),
		).SetNextDueAt(now).SetPriority(metadatarefresh.PriorityChange).Save(ctx)
		if err != nil {
			return marked, err
		}
		marked += n
	}
	return marked, nil
}

// CountMissingMovies counts library entries whose active TMDb ID returned 404.
func (repo *Repository) CountMissingMovies(ctx context.Context) (int, error) {
	return repo.db.Catalog.ExternalID.Query().Where(LibraryMovieIDs(), func(s *sql.Selector) {
		docs := sql.Table(metadatadoc.Table)
		s.Where(sql.Exists(sql.Select(docs.C(metadatadoc.FieldID)).From(docs).Where(sql.And(
			sql.EQ(docs.C(metadatadoc.FieldSource), "tmdb"),
			sql.EQ(docs.C(metadatadoc.FieldKind), "movie"),
			sql.EQ(docs.C(metadatadoc.FieldStatus), "not_found"),
			sql.ColumnsEQ(docs.C(metadatadoc.FieldSourceID), s.C(externalid.FieldValue))))))
	}).Count(ctx)
}
