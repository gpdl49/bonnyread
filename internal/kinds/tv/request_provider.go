package tv

import (
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvassemble"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvresolve"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
)

type ResolvedRequestTarget struct {
	seriesID int64
	seasons  []int
}

func (s *Catalogue) ResolveRequestTarget(ctx context.Context, target request.ExternalTarget, checkReference request.CheckExternalReference) (*ResolvedRequestTarget, error) {
	ref := metadata.Ref{Source: tvdb.SourceID, Kind: metadata.Series, ID: target.ID}
	namespace := "series"
	if target.Provider == "tmdb" {
		namespace = "tv"
	}
	known, err := metadatarepo.FindIdentity(ctx, s.db.Catalog, target.Provider, namespace, target.ID)
	if err != nil {
		return nil, err
	}
	if known != nil && known.EntityID != nil {
		row, err := SeriesRecord(ctx, s.db.Catalog, *known.EntityID)
		if err != nil {
			return nil, err
		}
		if target.Provider == "tmdb" || row.Value != target.ID {
			if err := checkReference(ctx, "tvdb", "series", row.Value); err != nil {
				return nil, err
			}
		}
		if row.Edges.Entity.CatalogState != entity.CatalogStateStub {
			return &ResolvedRequestTarget{seriesID: *known.EntityID, seasons: target.SeasonNumbers}, nil
		}
	}
	var imdbID string
	var tmdbID int64
	if target.Provider == "tmdb" {
		tmdbID, _ = strconv.ParseInt(target.ID, 10, 64)
		resolved, err := tvresolve.Resolve(ctx, s.tmdb, s.tvdb, metadata.Ref{Source: tmdb.SourceID, Kind: metadata.Series, ID: target.ID})
		if selection, ok := errors.AsType[*tvresolve.SelectionRequired](err); ok {
			candidates := make([]request.MetadataCandidate, 0, len(selection.Candidates))
			for _, match := range selection.Candidates {
				name := strings.TrimSpace(match.Name)
				if name == "" {
					name = "TVDB series " + match.Ref.ID
				}
				candidates = append(candidates, request.MetadataCandidate{MetadataId: "tvdb:" + match.Ref.ID, Title: name})
			}
			return nil, &request.MetadataSelection{
				Detail: "This TMDb series matches several TVDB series. Request the chosen TVDB series.", Candidates: candidates}
		}
		if err != nil {
			return nil, ProviderProblem(err)
		}
		ref, imdbID = resolved.Ref, resolved.IMDbID
		if err := checkReference(ctx, "tvdb", "series", ref.ID); err != nil {
			return nil, err
		}
	}
	snapshot, err := s.assembler.Assemble(ctx, ref)
	if err != nil {
		return nil, ProviderProblem(err)
	}
	snapshot.Series.IMDbID = imdbID
	series, _, err := tvassemble.Ingest(ctx, snapshot, func(ctx context.Context, input model.TVCatalogSeries) (*ent.Entity, bool, error) {
		return tvcatalog.IngestTVSeries(ctx, s.db, input)
	})
	if errors.Is(err, tvcatalog.ErrTVCatalogDiffers) {
		return nil, problem(http.StatusConflict, "conflict", "This series already exists with different catalog metadata.")
	}
	if err != nil {
		return nil, err
	}
	if tvdbID, err := strconv.ParseInt(ref.ID, 10, 64); err == nil {
		s.ProjectSceneMappings(ctx, tvdbID) // MET-030
	}
	s.TrackSeries(ctx, series.ID, snapshot, tmdbID) // TMDb id, anime ids, refresh root
	return &ResolvedRequestTarget{seriesID: series.ID, seasons: target.SeasonNumbers}, nil
}

func (r *ResolvedRequestTarget) Apply(ctx context.Context, tx *store.Tx, scope *request.Scope) error {
	scope.EntityID = r.seriesID
	for _, number := range r.seasons {
		season, err := tx.Catalog.Entity.Query().Where(entity.KindEQ(entity.KindSeason), entity.ParentIDEQ(r.seriesID),
			entity.NumberEQ(number), entity.CatalogStateNEQ(entity.CatalogStateTombstoned)).Only(ctx)
		if err != nil {
			return problem(http.StatusUnprocessableEntity, "validation_failed", "The series has no season "+strconv.Itoa(number)+".")
		}
		scope.ChildEntityIDs = append(scope.ChildEntityIDs, season.ID)
	}
	return nil
}
