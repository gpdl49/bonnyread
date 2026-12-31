package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

func (s *server) Live(context.Context, gen.LiveRequestObject) (gen.LiveResponseObject, error) {
	return gen.Live204Response{}, nil
}

func (s *server) Ready(ctx context.Context, _ gen.ReadyRequestObject) (gen.ReadyResponseObject, error) {
	if err := s.backend.Ready(ctx); err != nil {
		return nil, &Problem{Status: 503, Code: "internal_error", Detail: "The service is not ready."}
	}
	return gen.Ready204Response{}, nil
}

func (s *server) GetMeta(ctx context.Context, _ gen.GetMetaRequestObject) (gen.GetMetaResponseObject, error) {
	response, err := s.execute(ctx, Call{}, http.StatusOK, false, false)
	info, _ := ctx.Value(requestInfoKey).(requestInfo)
	if err != nil || s.sessionCookieName(info.tls) != plainSessionCookie {
		return response, err
	}
	var meta map[string]json.RawMessage
	if err := json.Unmarshal(response.reply.Body, &meta); err != nil || meta == nil {
		return nil, errors.New("backend returned invalid server metadata")
	}
	meta["insecureSessionCookie"] = json.RawMessage("true")
	response.reply.Body, err = json.Marshal(meta)
	return response, err
}

func (s *server) ListItems(ctx context.Context, req gen.ListItemsRequestObject) (gen.ListItemsResponseObject, error) {
	return s.execute(ctx, Call{Cursor: deref(req.Params.Cursor), Limit: deref(req.Params.Limit)}, 200, false, false)
}

func (s *server) MonitorMovie(ctx context.Context, req gen.MonitorMovieRequestObject) (gen.MonitorMovieResponseObject, error) {
	return s.execute(ctx, Call{MetadataID: req.Body.MetadataId, SearchOnAdd: deref(req.Body.SearchOnAdd), MinimumAvailability: string(deref(req.Body.MinimumAvailability)), IdempotencyKey: deref(req.Params.IdempotencyKey)}, 201, false, false)
}

func (s *server) SetMovieAvailability(ctx context.Context, req gen.SetMovieAvailabilityRequestObject) (gen.SetMovieAvailabilityResponseObject, error) {
	return s.execute(ctx, Call{ItemID: req.ItemId, SlotID: deref(req.Body.SlotId),
		MinimumAvailability: string(req.Body.MinimumAvailability)}, http.StatusNoContent, false, false)
}

func (r replyResponse) VisitSetMovieAvailabilityResponse(w http.ResponseWriter) error {
	w.WriteHeader(r.reply.Status)
	return nil
}

func (s *server) SearchMovieMetadata(ctx context.Context, req gen.SearchMovieMetadataRequestObject) (gen.SearchMovieMetadataResponseObject, error) {
	return s.execute(ctx, Call{MetadataQuery: req.Params.Q}, http.StatusOK, false, false)
}

func (s *server) SearchTVMetadata(ctx context.Context, req gen.SearchTVMetadataRequestObject) (gen.SearchTVMetadataResponseObject, error) {
	return s.execute(ctx, Call{MetadataQuery: req.Params.Q}, http.StatusOK, false, false)
}

func (s *server) ListTVSeries(ctx context.Context, req gen.ListTVSeriesRequestObject) (gen.ListTVSeriesResponseObject, error) {
	return s.execute(ctx, Call{Cursor: deref(req.Params.Cursor), Limit: deref(req.Params.Limit)}, http.StatusOK, false, false)
}

func (s *server) AddTVSeries(ctx context.Context, req gen.AddTVSeriesRequestObject) (gen.AddTVSeriesResponseObject, error) {
	return s.execute(ctx, Call{MetadataID: req.Body.MetadataId}, http.StatusOK, false, false)
}

func (s *server) GetTVSeriesDetails(ctx context.Context, req gen.GetTVSeriesDetailsRequestObject) (gen.GetTVSeriesDetailsResponseObject, error) {
	return s.execute(ctx, Call{SeriesID: req.SeriesId}, http.StatusOK, false, false)
}

func (s *server) RefreshTVSeries(ctx context.Context, req gen.RefreshTVSeriesRequestObject) (gen.RefreshTVSeriesResponseObject, error) {
	return s.execute(ctx, Call{SeriesID: req.SeriesId}, http.StatusOK, false, false)
}

func (s *server) SetTVSeriesType(ctx context.Context, req gen.SetTVSeriesTypeRequestObject) (gen.SetTVSeriesTypeResponseObject, error) {
	return s.execute(ctx, Call{SeriesID: req.SeriesId, SeriesType: string(req.Body.SeriesType)}, http.StatusOK, false, false)
}

func (s *server) SetTVEpisodeMonitoring(ctx context.Context, req gen.SetTVEpisodeMonitoringRequestObject) (gen.SetTVEpisodeMonitoringResponseObject, error) {
	return s.execute(ctx, Call{SeriesID: req.SeriesId, EpisodeID: req.EpisodeId, Monitored: req.Body.Monitored}, http.StatusOK, false, false)
}

func (s *server) ListTVWanted(ctx context.Context, req gen.ListTVWantedRequestObject) (gen.ListTVWantedResponseObject, error) {
	return s.execute(ctx, Call{Cursor: deref(req.Params.Cursor), Limit: deref(req.Params.Limit)}, http.StatusOK, false, false)
}

func (s *server) CreateTVEpisodeSearch(ctx context.Context, req gen.CreateTVEpisodeSearchRequestObject) (gen.CreateTVEpisodeSearchResponseObject, error) {
	return s.execute(ctx, Call{SeriesID: req.SeriesId, EpisodeID: req.EpisodeId, IdempotencyKey: req.Params.IdempotencyKey}, http.StatusAccepted, true, false)
}

func (s *server) CreateTVSeasonSearch(ctx context.Context, req gen.CreateTVSeasonSearchRequestObject) (gen.CreateTVSeasonSearchResponseObject, error) {
	return s.execute(ctx, Call{SeriesID: req.SeriesId, SeasonID: req.SeasonId, IdempotencyKey: req.Params.IdempotencyKey}, http.StatusAccepted, true, true)
}

func (s *server) GetTVSeasonSearch(ctx context.Context, req gen.GetTVSeasonSearchRequestObject) (gen.GetTVSeasonSearchResponseObject, error) {
	return s.execute(ctx, Call{JobID: req.JobId}, http.StatusOK, false, false)
}

func (s *server) GrabTVSeasonPack(ctx context.Context, req gen.GrabTVSeasonPackRequestObject) (gen.GrabTVSeasonPackResponseObject, error) {
	return s.execute(ctx, Call{JobID: req.JobId, ResultID: req.CandidateId, IdempotencyKey: req.Params.IdempotencyKey}, http.StatusAccepted, true, false)
}

func (s *server) ListTVSearchResults(ctx context.Context, req gen.ListTVSearchResultsRequestObject) (gen.ListTVSearchResultsResponseObject, error) {
	return s.execute(ctx, Call{
		SearchID: req.SearchId.String(), IndexerID: deref(req.Params.IndexerId),
		Cursor: deref(req.Params.Cursor), Limit: deref(req.Params.Limit),
	}, http.StatusOK, false, false)
}

func (s *server) GrabTVRelease(ctx context.Context, req gen.GrabTVReleaseRequestObject) (gen.GrabTVReleaseResponseObject, error) {
	return s.execute(ctx, Call{SearchID: req.SearchId.String(), ResultID: req.ResultId, IdempotencyKey: req.Params.IdempotencyKey}, http.StatusAccepted, true, true)
}

func (s *server) ListTVPackReservations(ctx context.Context, req gen.ListTVPackReservationsRequestObject) (gen.ListTVPackReservationsResponseObject, error) {
	return s.execute(ctx, Call{Cursor: deref(req.Params.Cursor), Limit: deref(req.Params.Limit)}, http.StatusOK, false, false)
}

func (s *server) RetryTVPackReservation(ctx context.Context, req gen.RetryTVPackReservationRequestObject) (gen.RetryTVPackReservationResponseObject, error) {
	return s.execute(ctx, Call{ReservationID: req.ReservationId.String(), Version: req.Body.Version, IdempotencyKey: req.Params.IdempotencyKey}, http.StatusAccepted, true, false)
}

func (s *server) ListTVDownloads(ctx context.Context, req gen.ListTVDownloadsRequestObject) (gen.ListTVDownloadsResponseObject, error) {
	return s.execute(ctx, Call{Cursor: deref(req.Params.Cursor), Limit: deref(req.Params.Limit)}, http.StatusOK, false, false)
}

func (s *server) RetryMovieImport(ctx context.Context, req gen.RetryMovieImportRequestObject) (gen.RetryMovieImportResponseObject, error) {
	return s.execute(ctx, Call{DownloadID: req.DownloadId.String(), Version: req.Body.Version, IdempotencyKey: req.Params.IdempotencyKey}, http.StatusAccepted, true, true)
}

func (s *server) RetryTVImport(ctx context.Context, req gen.RetryTVImportRequestObject) (gen.RetryTVImportResponseObject, error) {
	return s.execute(ctx, Call{DownloadID: req.DownloadId.String(), Version: req.Body.Version, IdempotencyKey: req.Params.IdempotencyKey}, http.StatusAccepted, true, true)
}

func (s *server) FailDownload(ctx context.Context, req gen.FailDownloadRequestObject) (gen.FailDownloadResponseObject, error) {
	return s.execute(ctx, Call{DownloadID: req.DownloadId.String(), Version: req.Body.Version, Blocklist: req.Body.Blocklist,
		Search: req.Body.Search, IdempotencyKey: req.Params.IdempotencyKey}, http.StatusOK, true, false)
}

func (s *server) RemoveDownload(ctx context.Context, req gen.RemoveDownloadRequestObject) (gen.RemoveDownloadResponseObject, error) {
	return s.execute(ctx, Call{DownloadID: req.DownloadId.String(), Version: req.Body.Version, DeleteData: req.Body.DeleteData,
		IdempotencyKey: req.Params.IdempotencyKey}, http.StatusOK, true, false)
}

func (s *server) IgnoreDownload(ctx context.Context, req gen.IgnoreDownloadRequestObject) (gen.IgnoreDownloadResponseObject, error) {
	return s.execute(ctx, Call{DownloadID: req.DownloadId.String(), Version: req.Body.Version,
		IdempotencyKey: req.Params.IdempotencyKey}, http.StatusOK, true, false)
}

func (s *server) CreateSearch(ctx context.Context, req gen.CreateSearchRequestObject) (gen.CreateSearchResponseObject, error) {
	return s.execute(ctx, Call{ItemID: req.Body.ItemId, IdempotencyKey: req.Params.IdempotencyKey}, 202, true, false)
}

func (s *server) ListSearchResults(ctx context.Context, req gen.ListSearchResultsRequestObject) (gen.ListSearchResultsResponseObject, error) {
	return s.execute(ctx, Call{
		SearchID: req.SearchId.String(), IndexerID: deref(req.Params.IndexerId),
		Cursor: deref(req.Params.Cursor), Limit: deref(req.Params.Limit),
	}, 200, false, false)
}

func (s *server) GrabRelease(ctx context.Context, req gen.GrabReleaseRequestObject) (gen.GrabReleaseResponseObject, error) {
	return s.execute(ctx, Call{SearchID: req.SearchId.String(), ResultID: req.ResultId, IdempotencyKey: req.Params.IdempotencyKey}, 202, true, true)
}

func (s *server) ReindexLibrary(ctx context.Context, req gen.ReindexLibraryRequestObject) (gen.ReindexLibraryResponseObject, error) {
	return s.execute(ctx, Call{IdempotencyKey: req.Params.IdempotencyKey}, 202, true, true)
}

func (s *server) GetJob(ctx context.Context, req gen.GetJobRequestObject) (gen.GetJobResponseObject, error) {
	return s.execute(ctx, Call{JobID: req.JobId}, 200, false, false)
}

func (s *server) ListDownloads(ctx context.Context, req gen.ListDownloadsRequestObject) (gen.ListDownloadsResponseObject, error) {
	return s.execute(ctx, Call{Cursor: deref(req.Params.Cursor), Limit: deref(req.Params.Limit)}, 200, false, false)
}

func deref[T any](p *T) T {
	if p != nil {
		return *p
	}
	var zero T
	return zero
}

type replyResponse struct {
	reply      Reply
	sendReplay bool
}

func (s *server) execute(ctx context.Context, call Call, status int, sendReplay, requireLocation bool) (replyResponse, error) {
	info, _ := ctx.Value(requestInfoKey).(requestInfo)
	call.Operation, call.RequestHash = info.operation, info.hash
	reply, err := s.backend.Execute(ctx, call)
	if err != nil {
		return replyResponse{}, err
	}
	if reply.Status != status || !json.Valid(reply.Body) || (requireLocation && reply.Location == "") {
		return replyResponse{}, errors.New("backend returned an invalid success reply")
	}
	if reply.Location != "" {
		reply.Location = mountPath(ctx) + reply.Location
	}
	return replyResponse{reply: reply, sendReplay: sendReplay || reply.Replayed}, nil
}

// These strict visitors preserve the backend's serialized representation on replay.
func (r replyResponse) write(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "application/json")
	if r.reply.Location != "" {
		w.Header().Set("Location", r.reply.Location)
	}
	if r.sendReplay {
		w.Header().Set("Idempotent-Replayed", strconv.FormatBool(r.reply.Replayed))
	}
	w.WriteHeader(r.reply.Status)
	_, _ = w.Write(r.reply.Body)
	return nil
}

func (r replyResponse) VisitGetMetaResponse(w http.ResponseWriter) error           { return r.write(w) }
func (r replyResponse) VisitListItemsResponse(w http.ResponseWriter) error         { return r.write(w) }
func (r replyResponse) VisitMonitorMovieResponse(w http.ResponseWriter) error      { return r.write(w) }
func (r replyResponse) VisitCreateSearchResponse(w http.ResponseWriter) error      { return r.write(w) }
func (r replyResponse) VisitListSearchResultsResponse(w http.ResponseWriter) error { return r.write(w) }
func (r replyResponse) VisitGrabReleaseResponse(w http.ResponseWriter) error       { return r.write(w) }
func (r replyResponse) VisitReindexLibraryResponse(w http.ResponseWriter) error    { return r.write(w) }
func (r replyResponse) VisitGetJobResponse(w http.ResponseWriter) error            { return r.write(w) }
func (r replyResponse) VisitListDownloadsResponse(w http.ResponseWriter) error     { return r.write(w) }
func (r replyResponse) VisitSearchTVMetadataResponse(w http.ResponseWriter) error  { return r.write(w) }
func (r replyResponse) VisitListTVSeriesResponse(w http.ResponseWriter) error      { return r.write(w) }
func (r replyResponse) VisitAddTVSeriesResponse(w http.ResponseWriter) error       { return r.write(w) }
func (r replyResponse) VisitGetTVSeriesDetailsResponse(w http.ResponseWriter) error {
	return r.write(w)
}
func (r replyResponse) VisitRefreshTVSeriesResponse(w http.ResponseWriter) error { return r.write(w) }
func (r replyResponse) VisitSetTVSeriesTypeResponse(w http.ResponseWriter) error { return r.write(w) }
func (r replyResponse) VisitSetTVEpisodeMonitoringResponse(w http.ResponseWriter) error {
	return r.write(w)
}
func (r replyResponse) VisitListTVWantedResponse(w http.ResponseWriter) error { return r.write(w) }
func (r replyResponse) VisitCreateTVEpisodeSearchResponse(w http.ResponseWriter) error {
	return r.write(w)
}
func (r replyResponse) VisitCreateTVSeasonSearchResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (r replyResponse) VisitGetTVSeasonSearchResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (r replyResponse) VisitListTVSearchResultsResponse(w http.ResponseWriter) error {
	return r.write(w)
}
func (r replyResponse) VisitGrabTVReleaseResponse(w http.ResponseWriter) error { return r.write(w) }
func (r replyResponse) VisitListTVPackReservationsResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (r replyResponse) VisitRetryTVPackReservationResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (r replyResponse) VisitGrabTVSeasonPackResponse(w http.ResponseWriter) error { return r.write(w) }
func (r replyResponse) VisitListTVDownloadsResponse(w http.ResponseWriter) error  { return r.write(w) }
func (r replyResponse) VisitRetryMovieImportResponse(w http.ResponseWriter) error { return r.write(w) }
func (r replyResponse) VisitRetryTVImportResponse(w http.ResponseWriter) error    { return r.write(w) }
func (r replyResponse) VisitFailDownloadResponse(w http.ResponseWriter) error     { return r.write(w) }
func (r replyResponse) VisitRemoveDownloadResponse(w http.ResponseWriter) error   { return r.write(w) }
func (r replyResponse) VisitIgnoreDownloadResponse(w http.ResponseWriter) error   { return r.write(w) }

func (r replyResponse) VisitSearchMovieMetadataResponse(w http.ResponseWriter) error {
	return r.write(w)
}
