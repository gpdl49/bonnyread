package api

import (
	"context"
	"net/http"
	"path/filepath"
	"strconv"
	"time"

	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/domain/library/movieavailability"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type MovieCatalogue interface {
	ResolveAdoptionProposals(context.Context, []libraryadoption.Candidate)
	RootsInScope(context.Context, *ent.Client, access.Scope) (bool, []string, error)
	ConfirmAdoption(context.Context, *libraryroots.Service, access.Principal, *libraryroots.AdoptionConfirmation,
		func(context.Context, *ent.Client, *catalogrow.Movie, []catalogrow.MovieFile) error) error
	AuthorizeMonitor(context.Context, *ent.Client, access.Principal) error
	Monitor(context.Context, *store.Tx, access.Principal, acquisition.Movie, bool, error, ...titleslot.MinimumAvailability) (*catalogrow.Movie, error)
	Lookup(context.Context, string) (acquisition.Movie, error)
	VisitItems(context.Context, *ent.Client, access.Principal, func(*catalogrow.Movie, []catalogrow.MovieFile) error) error
	FileExtras(context.Context, *ent.Client, int64) ([]*ent.CatalogFileExtra, error)
	DownloadViews(context.Context, *ent.Client, access.Principal) ([]downloads.DownloadView, error)
	SearchMetadata(context.Context, access.Principal, string) ([]metadata.SearchResult, error)
}

type MovieSearch interface {
	SetAvailability(context.Context, *store.Tx, access.Principal, string, string, titleslot.MinimumAvailability) error
	AuthorizeImportRetry(context.Context, *ent.Client, access.Principal, string) error
	RetryImport(context.Context, *store.Tx, *identity.AuditSink, string, int64, string) (*rivertype.JobRow, error)
	Create(context.Context, *store.Tx, access.Principal, string) (string, error)
	Grab(context.Context, *store.Tx, access.Principal, string, string, evaluate.Space) (*rivertype.JobRow, error)
	EnqueueReindex(context.Context, *store.Tx, access.Principal) (*rivertype.JobRow, error)
	Results(context.Context, access.Principal, string, string) ([]model.Release, error)
}

type MovieAPI struct {
	client    func() *ent.Client
	catalogue func() MovieCatalogue
	search    func() MovieSearch
	slot      string
	problem   func(error) error
}

func NewMovieAPI(client func() *ent.Client, catalogue func() MovieCatalogue, search func() MovieSearch, slot string, problem func(error) error) *MovieAPI {
	return &MovieAPI{client: client, catalogue: catalogue, search: search, slot: slot, problem: problem}
}

func (api *MovieAPI) AuthorizeImportRetry(ctx context.Context, catalog *ent.Client, id string) error {
	return api.problem(api.search().AuthorizeImportRetry(ctx, catalog, RequestPrincipal(ctx), id))
}

func (api *MovieAPI) RetryImport(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, id string, version int64) (Reply, error) {
	job, err := api.search().RetryImport(ctx, tx, audit, id, version, RequestPrincipal(ctx).UserID)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	return AcceptedJob(job)
}

func (api *MovieAPI) ListItems(ctx context.Context, call Call) (Reply, error) {
	bodies := []map[string]any{}
	client := api.client()
	delay, err := movieavailability.DelayDays(ctx, client)
	if err != nil {
		return Reply{}, err
	}
	now := time.Now()
	err = api.catalogue().VisitItems(ctx, client, RequestPrincipal(ctx), func(item *catalogrow.Movie, files []catalogrow.MovieFile) error {
		body, err := api.itemBodyAt(ctx, client, item, files, delay, now)
		if err != nil {
			return err
		}
		bodies = append(bodies, body)
		return nil
	})
	if err != nil {
		return Reply{}, err
	}
	return Page(call, "items", bodies)
}

func MovieItemBody(movie *catalogrow.Movie, files []catalogrow.MovieFile) map[string]any {
	paths := make([]map[string]any, 0, len(files))
	for _, file := range files {
		source := catalogfile.SourceImport
		if file.Source != nil {
			source = *file.Source
		}
		paths = append(paths, map[string]any{"id": file.ID, "path": file.Path, "source": source, "sizeBytes": file.SizeBytes})
	}
	body := map[string]any{"id": movie.APIID(), "metadataId": movie.MetadataID, "title": movie.Title, "year": movie.Year, "slot": movie.Slot, "monitored": movie.Monitored, "searchHold": movie.SearchHold, "itemSlotId": movie.ItemSlotID, "files": paths}
	if movie.TitleID != 0 {
		body["titleId"] = strconv.FormatInt(movie.TitleID, 10)
	}
	return body
}

func (api *MovieAPI) ItemResponse(ctx context.Context, catalog *ent.Client, item *catalogrow.Movie, files []catalogrow.MovieFile) (Reply, error) {
	body, err := api.itemBody(ctx, catalog, item, files)
	if err != nil {
		return Reply{}, err
	}
	return Response(200, body)
}

func (api *MovieAPI) itemBody(ctx context.Context, catalog *ent.Client, item *catalogrow.Movie, files []catalogrow.MovieFile) (map[string]any, error) {
	delay, err := movieavailability.DelayDays(ctx, catalog)
	if err != nil {
		return nil, err
	}
	return api.itemBodyAt(ctx, catalog, item, files, delay, time.Now())
}

func (api *MovieAPI) itemBodyAt(ctx context.Context, catalog *ent.Client, item *catalogrow.Movie, files []catalogrow.MovieFile, delay int, now time.Time) (map[string]any, error) {
	body := MovieItemBody(item, files)
	status := movieavailability.FromProjection(item.TMDbMetadata, item.ReleaseAt, item.MinimumAvailability, delay, now)
	body["minimumAvailability"] = status.Minimum
	body["availabilityPending"] = !status.Available
	if status.On != nil {
		body["availableOn"] = status.On
	}
	paths := body["files"].([]map[string]any)
	if item.Monitored {
		for index, file := range files {
			paths[index]["rootId"] = file.RootFolderID
			if file.Transfer != nil {
				paths[index]["transfer"] = *file.Transfer
			}
		}
		return body, nil
	}
	body["slotPath"] = item.SlotPath
	for index, file := range files {
		extras, err := api.catalogue().FileExtras(ctx, catalog, file.ID)
		if err != nil {
			return nil, err
		}
		list := make([]gen.LibraryExtra, 0, len(extras))
		for _, extra := range extras {
			list = append(list, LibraryExtra(filepath.ToSlash(extra.Path), gen.LibraryExtraKind(extra.Kind),
				extra.Managed, extra.Language, extra.Forced, extra.HearingImpaired))
		}
		paths[index]["rootId"] = file.RootFolderID
		if file.Transfer != nil {
			paths[index]["transfer"] = *file.Transfer
		}
		paths[index]["extras"] = list
	}
	return body, nil
}

func LibraryExtra(path string, kind gen.LibraryExtraKind, managed bool, language string, forced, hearingImpaired bool) gen.LibraryExtra {
	extra := gen.LibraryExtra{Path: path, Kind: kind, Managed: managed}
	if kind == gen.Subtitle {
		extra.Language, extra.Forced, extra.HearingImpaired = &language, &forced, &hearingImpaired
	}
	return extra
}
func (api *MovieAPI) ListDownloads(ctx context.Context, call Call) (Reply, error) {
	views, err := api.catalogue().DownloadViews(ctx, api.client(), RequestPrincipal(ctx))
	if err != nil {
		return Reply{}, err
	}
	bodies := make([]map[string]any, 0, len(views))
	for _, view := range views {
		row := view.Row
		// A movie Download's item is its target's item (DLD-047).
		itemID := ""
		if len(row.Edges.Targets) > 0 {
			itemID = strconv.FormatInt(row.Edges.Targets[0].ItemID, 10)
		}
		body := map[string]any{"id": row.ID, "itemId": itemID, "phase": row.Phase, "detail": row.Detail, "releaseTitle": row.ReleaseTitle, "version": row.Version}
		if row.ClientID != "" {
			body["clientId"] = row.ClientID
		}
		if row.HeldClientID != "" {
			body["heldClientId"] = row.HeldClientID
		}
		if view.Torrent != nil {
			body["torrent"] = view.Torrent
		}
		if len(view.PolicyClocks) > 0 {
			body["policyClocks"] = view.PolicyClocks
		}
		bodies = append(bodies, body)
	}
	return Page(call, "downloads", bodies)
}

func (api *MovieAPI) SearchResults(ctx context.Context, call Call) (Reply, error) {
	releases, err := api.search().Results(ctx, RequestPrincipal(ctx), call.SearchID, call.IndexerID)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	return Page(call, "search:"+call.SearchID+":"+call.IndexerID, SearchResultBodies(releases, api.slot))
}

func SearchResultBodies(releases []model.Release, slot string) []map[string]any {
	// Accepted releases are ranked together across indexers by their stored
	// rank keys (EVL-081); rejected releases follow (EVL-100).
	ranked := evaluation.RankReleases(releases)
	bodies := make([]map[string]any, 0, len(ranked))
	for _, release := range ranked {
		protocol := release.Protocol
		if protocol == "" {
			protocol = model.ProtocolUsenet
		}
		body := map[string]any{
			"id": release.ID, "title": release.Title, "accepted": release.Accepted, "reasons": release.Reasons,
			"slot": slot, "protocol": protocol,
		}
		if release.Evaluation != nil {
			body["evaluation"] = EvaluationBody(release)
		}
		bodies = append(bodies, body)
	}
	return bodies
}

func (api *MovieAPI) SearchMetadata(ctx context.Context, query string) (Reply, error) {
	rows, err := api.catalogue().SearchMetadata(ctx, RequestPrincipal(ctx), query)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	results := make([]gen.MovieMetadataResult, 0, len(rows))
	for _, row := range rows {
		results = append(results, gen.MovieMetadataResult{MetadataId: row.MetadataID, Title: row.Title, Year: row.Year})
	}
	return Response(http.StatusOK, gen.MovieMetadataResults{Results: results})
}

func (api *MovieAPI) AuthorizeMonitor(ctx context.Context) error {
	return AccessProblem(api.catalogue().AuthorizeMonitor(ctx, api.client(), RequestPrincipal(ctx)))
}

func (api *MovieAPI) Monitor(ctx context.Context, tx *store.Tx, input acquisition.Movie, searchOnAdd bool, providerErr error, minimum string) (Reply, error) {
	row, err := api.catalogue().Monitor(ctx, tx, RequestPrincipal(ctx), input, searchOnAdd, providerErr, titleslot.MinimumAvailability(minimum))
	if err != nil {
		return Reply{}, api.problem(err)
	}
	body, err := api.itemBody(ctx, tx.Catalog, row, nil)
	if err != nil {
		return Reply{}, err
	}
	return Response(201, body)
}

func (api *MovieAPI) CreateSearch(ctx context.Context, tx *store.Tx, itemID string) (Reply, error) {
	id, err := api.search().Create(ctx, tx, RequestPrincipal(ctx), itemID)
	if err != nil {
		return Reply{}, err
	}
	return Response(202, map[string]string{"searchId": id})
}

func (api *MovieAPI) Grab(ctx context.Context, tx *store.Tx, searchID, resultID string, clientSpace evaluate.Space) (Reply, error) {
	job, err := api.search().Grab(ctx, tx, RequestPrincipal(ctx), searchID, resultID, clientSpace)
	if err != nil {
		return Reply{}, err
	}
	return AcceptedJob(job)
}

func (api *MovieAPI) Reindex(ctx context.Context, tx *store.Tx) (Reply, error) {
	job, err := api.search().EnqueueReindex(ctx, tx, RequestPrincipal(ctx))
	if err != nil {
		return Reply{}, err
	}
	return AcceptedJob(job)
}

func (api *MovieAPI) Lookup(ctx context.Context, metadataID string) (acquisition.Movie, error) {
	row, err := api.catalogue().Lookup(ctx, metadataID)
	return row, api.problem(err)
}
