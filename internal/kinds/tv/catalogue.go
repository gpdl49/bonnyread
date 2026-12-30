package tv

import (
	"entgo.io/ent/dialect/sql"
	"github.com/gpdl49/bonnyread/internal/domain/library"
	"github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/mappings"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/refresh"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvassemble"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvresolve"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type Catalogue struct {
	db        *store.Store
	tmdb      *tmdb.Client
	tvdb      *tvdb.Client
	assembler *tvassemble.Assembler
	now       func() time.Time
	wake      func(context.Context, *store.Tx, int64) error
}

func NewCatalogue(db *store.Store, tmdb *tmdb.Client, tvdb *tvdb.Client, assembler *tvassemble.Assembler, now func() time.Time, wake func(context.Context, *store.Tx, int64) error) *Catalogue {
	return &Catalogue{db: db, tmdb: tmdb, tvdb: tvdb, assembler: assembler, now: now, wake: wake}
}

type Problem struct {
	Status     int
	Code       string
	Detail     string
	Candidates []metadata.SearchResult
}

func (p *Problem) Error() string { return p.Code }

func problem(status int, code, detail string) error {
	return &Problem{Status: status, Code: code, Detail: detail}
}

func (s *Catalogue) SearchMetadata(ctx context.Context, title string) ([]metadata.SearchResult, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil, problem(http.StatusBadRequest, "validation_failed", "Enter a TV series title to search.")
	}
	page, err := s.tmdb.SearchTV(ctx, title, 1)
	if err != nil {
		return nil, ProviderProblem(err)
	}
	results := make([]metadata.SearchResult, 0, len(page.Results))
	seen := make(map[int64]bool, len(page.Results))
	for _, series := range page.Results {
		name := strings.TrimSpace(series.Name)
		if series.ID <= 0 || name == "" || seen[series.ID] {
			continue
		}
		seen[series.ID] = true
		candidate := metadata.SearchResult{MetadataID: "tmdb:" + strconv.FormatInt(series.ID, 10), Title: name}
		if year := series.Year(); year > 0 {
			candidate.Year = &year
		}
		results = append(results, candidate)
	}
	return results, nil
}

// IngestSeries resolves a `tmdb:` or `tvdb:` series id to TVDB, assembles
// its snapshot and ingests it into the catalog. It returns the series and its
// TVDB id. The caller authorizes.
func (s *Catalogue) IngestSeries(ctx context.Context, id string) (*ent.Entity, string, error) {
	source, value, _ := strings.Cut(id, ":")
	ref := metadata.Ref{Source: metadata.SourceID(source), Kind: metadata.Series, ID: value}
	numericID, err := strconv.ParseInt(value, 10, 64)
	if err != nil || numericID <= 0 || strconv.FormatInt(numericID, 10) != value || (ref.Source != tmdb.SourceID && ref.Source != tvdb.SourceID) {
		return nil, "", problem(http.StatusUnprocessableEntity, "validation_failed", "Choose a valid TMDb or TVDB series ID.")
	}
	namespace := "series"
	if ref.Source == tmdb.SourceID {
		namespace = "tv"
	}
	known, err := metadatarepo.FindIdentity(ctx, s.db.Catalog, source, namespace, value)
	if err != nil {
		return nil, "", err
	}
	if known != nil && known.EntityID != nil {
		row, err := s.db.Catalog.Entity.Get(ctx, *known.EntityID)
		if err != nil {
			return nil, "", err
		}
		native, err := SeriesRecord(ctx, s.db.Catalog, row.ID)
		if err != nil {
			return nil, "", err
		}
		if row.CatalogState != entity.CatalogStateStub {
			return row, native.Value, nil
		}
	}
	var imdbID string
	var tmdbID int64
	if ref.Source == tmdb.SourceID {
		tmdbID = numericID
		resolved, err := tvresolve.Resolve(ctx, s.tmdb, s.tvdb, ref)
		if selection, ok := errors.AsType[*tvresolve.SelectionRequired](err); ok {
			candidates := make([]metadata.SearchResult, 0, len(selection.Candidates))
			for _, match := range selection.Candidates {
				id := "tvdb:" + match.Ref.ID
				title := strings.TrimSpace(match.Name)
				if title == "" {
					title = "TVDB series " + match.Ref.ID
				}
				candidates = append(candidates, metadata.SearchResult{MetadataID: id, Title: title})
			}
			return nil, "", &Problem{Status: http.StatusConflict, Code: "metadata_selection_required",
				Detail: "Choose a TVDB series to add.", Candidates: candidates}
		}
		if err != nil {
			return nil, "", ProviderProblem(err)
		}
		ref, imdbID = resolved.Ref, resolved.IMDbID
	}
	snapshot, err := s.assembler.Assemble(ctx, ref)
	if err != nil {
		return nil, "", ProviderProblem(err)
	}
	snapshot.Series.IMDbID = imdbID
	series, _, err := tvassemble.Ingest(ctx, snapshot, func(ctx context.Context, input model.TVCatalogSeries) (*ent.Entity, bool, error) {
		return catalog.IngestTVSeries(ctx, s.db, input)
	})
	if errors.Is(err, catalog.ErrTVCatalogDiffers) {
		return nil, "", problem(http.StatusConflict, "conflict", "This series already exists with different catalog metadata.")
	}
	if err != nil {
		return nil, "", err
	}
	if tvdbID, err := strconv.ParseInt(ref.ID, 10, 64); err == nil {
		s.ProjectSceneMappings(ctx, tvdbID) // MET-030
	}
	s.TrackSeries(ctx, series.ID, snapshot, tmdbID)
	return series, ref.ID, nil
}

func ProviderProblem(err error) error {
	if errors.Is(err, metadata.ErrNotFound) {
		return problem(http.StatusNotFound, "not_found", "The provider could not find this TV series.")
	}
	if auth, ok := errors.AsType[*metadata.AuthError](err); ok {
		if auth.Credential.Source == tvdb.SourceID {
			return problem(http.StatusBadGateway, "upstream_auth_failed", "TVDB needs a valid credential.")
		}
		return problem(http.StatusBadGateway, "upstream_auth_failed", "TMDb needs a valid credential.")
	}
	return problem(http.StatusServiceUnavailable, "provider_unavailable", "The TV metadata provider is unavailable.")
}

// ProjectSceneMappings projects mappings for one series after it is added.
// A failure is logged: the hourly follow job projects again.
func (s *Catalogue) ProjectSceneMappings(ctx context.Context, tvdbID int64) {
	err := s.db.Transact(ctx, func(tx *store.Tx) error { return mappings.Project(ctx, tx.Catalog, tvdbID) })
	if err != nil {
		slog.WarnContext(ctx, "scene mapping projection failed", "tvdb", tvdbID, "error", err)
	}
}

func (s *Catalogue) refresher() *refresh.TV {
	return &refresh.TV{Store: s.db, Assembler: s.assembler, TMDb: s.tmdb, Now: s.now}
}

// TrackSeries records metadata and the refresh root after adding a series.
// A failure is logged so the planner can try again.
func (s *Catalogue) TrackSeries(ctx context.Context, seriesID int64, snapshot tvassemble.Snapshot, tmdbID int64) {
	if err := s.refresher().Track(metadata.WithLane(ctx, metadata.LaneAdd), seriesID, snapshot, tmdbID); err != nil {
		slog.WarnContext(ctx, "could not record metadata for a new series", "series", seriesID, "error", err)
	}
}

// MetadataRefresh resolves the current catalogue for each refresh.
type MetadataRefresh struct {
	catalogue func() *Catalogue
}

func NewMetadataRefresh(catalogue func() *Catalogue) *MetadataRefresh {
	return &MetadataRefresh{catalogue: catalogue}
}

func (s *MetadataRefresh) ApplyMetadataRoot(ctx context.Context, root *ent.MetadataRefresh) (refresh.Result, error) {
	return s.catalogue().ApplyMetadataRoot(ctx, root)
}

func (s *Catalogue) ApplyMetadataRoot(ctx context.Context, root *ent.MetadataRefresh) (refresh.Result, error) {
	refresher := s.refresher()
	refresher.Reconcile = s.reconcileTVIdentity
	return refresher.Refresh(ctx, root, func(ctx context.Context, snapshot tvassemble.Snapshot, at time.Time) (*ent.Entity, error) {
		return tvassemble.Refresh(ctx, snapshot, at, func(ctx context.Context, input model.TVCatalogSeries) (*ent.Entity, error) {
			verdicts, err := catalog.PrepareTVChildVerdicts(ctx, s.db, *root.EntityID, input, s.tvdb)
			if err != nil {
				return nil, err
			}
			verdicts.Wake = s.wake
			return catalog.RefreshTVSeriesWithVerdicts(ctx, s.db, input, verdicts)
		})
	})
}

func (s *Catalogue) ReadSeriesPage(ctx context.Context, after int64, limit int) ([]library.TVSeries, int64, error) {
	rows, err := s.db.Catalog.ExternalID.Query().Where(
		externalid.ProviderEQ(string(tvdb.SourceID)), externalid.NamespaceEQ(string(metadata.Series)), externalid.StateNEQ(externalid.StateMerged),
		externalid.HasEntityWith(entity.KindEQ(entity.KindSeries)), externalid.IDGT(after),
		func(s *sql.Selector) {
			earlier := sql.Table(externalid.Table).As("earlier")
			s.Where(sql.NotExists(sql.Select(earlier.C(externalid.FieldID)).From(earlier).Where(sql.And(
				sql.ColumnsEQ(earlier.C(externalid.FieldEntityID), s.C(externalid.FieldEntityID)),
				sql.EQ(earlier.C(externalid.FieldProvider), "tvdb"),
				sql.EQ(earlier.C(externalid.FieldNamespace), "series"),
				sql.EQ(earlier.C(externalid.FieldState), "deleted"),
				sql.ColumnsLT(earlier.C(externalid.FieldID), s.C(externalid.FieldID)),
				sql.EQ(s.C(externalid.FieldState), "deleted"),
			))))
		},
	).WithEntity().Order(externalid.ByID()).Limit(limit + 1).All(ctx)
	if err != nil {
		return nil, 0, err
	}
	var next int64
	items := make([]library.TVSeries, 0, min(len(rows), limit))
	if len(rows) > limit {
		next = rows[limit-1].ID
		rows = rows[:limit]
	}
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		if row.EntityID != nil {
			ids = append(ids, *row.EntityID)
		}
	}
	titles, err := SeriesTitleIDs(ctx, s.db.Catalog, ids...)
	if err != nil {
		return nil, 0, err
	}
	for _, row := range rows {
		series, err := row.Edges.EntityOrErr()
		if err != nil {
			return nil, 0, err
		}
		items = append(items, library.TVSeries{Entity: series, TVDBID: row.Value, TitleID: titles[series.ID]})
	}
	return items, next, nil
}

func (*Catalogue) ParseCatalogID(value string) (int64, error) { return ParseCatalogID(value) }

func (s *Catalogue) SeriesTitleIDs(ctx context.Context, ids ...int64) (map[int64]int64, error) {
	return SeriesTitleIDs(ctx, s.db.Catalog, ids...)
}
