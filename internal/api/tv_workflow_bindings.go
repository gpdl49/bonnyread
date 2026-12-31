package api

import (
	"encoding/base64"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"context"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

type TVSearch interface {
	ReadDownloads(context.Context, string, int) ([]*ent.Download, error)
	AuthorizeSearch(context.Context, string) (*ent.TVSearch, error)
	AuthorizeGrab(context.Context, *ent.Client, string) (*ent.TVSearch, error)
	ReadEpisodeSearchResults(context.Context, *ent.TVSearch, string) ([]model.Release, error)
	CreateEpisodeSearch(context.Context, *store.Tx, *ent.ItemSlot, string) (string, error)
	GrabRelease(context.Context, *store.Tx, *ent.TVSearch, string, string) (*rivertype.JobRow, error)
	RetryImport(context.Context, *store.Tx, *identity.AuditSink, string, int64, string) (*rivertype.JobRow, error)
	AuthorizePackRetry(context.Context, *store.Tx, string, string) (*ent.Download, error)
	RetryPackReservation(context.Context, *store.Tx, *identity.AuditSink, *ent.Download, int64) (downloads.PackRetryResult, error)
	EpisodeSearchSlot(context.Context, *ent.Client, string, string) (*ent.ItemSlot, error)
	SeasonSearchArgs(context.Context, *ent.Client, string, string, string) (workflow.Args, error)
	AuthorizeImportRetry(context.Context, *ent.Client, string) error
	ListPackReservations(context.Context, access.Principal, string, int) (downloads.PackReservationPage, error)
	AuthorizePackGrabJob(context.Context, *store.Tx, string, string) (*rivertype.JobRow, error)
	GrabSeasonPack(context.Context, *store.Tx, *rivertype.JobRow, string, access.Principal, func(context.Context, string, string) []byte) (downloads.PackReservation, error)
	ScopeSeasonReplay(string, string, workflow.Args) (string, string)
	CreateSeasonSearch(context.Context, *store.Tx, workflow.Args) (*rivertype.JobRow, error)
	ReadSeasonSearchJob(context.Context, string, string) (*rivertype.JobRow, error)
}

func (api *TVAPI) ListPackReservations(ctx context.Context, call Call) (Reply, error) {
	page, err := api.search().ListPackReservations(ctx, RequestPrincipal(ctx), call.Cursor, call.Limit)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	result := gen.TVPackReservationPage{
		Items:      make([]gen.TVPackReservation, 0, len(page.Items)),
		NextCursor: nullable.NewNullNullable[string](),
	}
	if page.NextCursor != "" {
		result.NextCursor = nullable.NewNullableWithValue(page.NextCursor)
	}
	for _, reservation := range page.Items {
		body, err := TVPackReservationBody(reservation)
		if err != nil {
			return Reply{}, err
		}
		result.Items = append(result.Items, body)
	}
	return Response(http.StatusOK, result)
}

func TVPackReservationBody(row downloads.PackReservation) (gen.TVPackReservation, error) {
	body := gen.TVPackReservation{
		Id: row.ID, CreatedAt: row.CreatedAt, TitleSlotId: strconv.FormatInt(row.TitleSlotID, 10),
		SeasonId: strconv.FormatInt(row.SeasonID, 10), RootFolderId: row.RootFolderID,
		FullSeason: row.FullSeason, Phase: gen.TVPackReservationPhase(row.Phase), Version: row.Version,
		HeldClaims: make([]gen.TVPackHeldClaim, 0, len(row.HeldClaims)),
	}
	for _, claim := range row.HeldClaims {
		body.HeldClaims = append(body.HeldClaims, gen.TVPackHeldClaim{
			ItemSlotId: strconv.FormatInt(claim.ItemSlotID, 10), Episode: claim.Episode, Gain: claim.Gain,
		})
	}
	if row.RecoveryReason != "" {
		reason := gen.TVPackRecoveryReason(row.RecoveryReason)
		body.RecoveryReason = &reason
	}
	if row.CoveredEpisodes != nil {
		body.CoveredEpisodes = &row.CoveredEpisodes
	}
	if row.TargetEpisodes != nil {
		body.TargetEpisodes = &row.TargetEpisodes
	}
	var err error
	body.Torrent, err = DownloadTorrentBody(row.Torrent)
	return body, err
}

func DownloadTorrentBody(state map[string]any) (*gen.DownloadTorrent, error) {
	if state == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	var body gen.DownloadTorrent
	if err := json.Unmarshal(encoded, &body); err != nil {
		return nil, err
	}
	return &body, nil
}

func (api *TVAPI) AuthorizePackGrabJob(ctx context.Context, tx *store.Tx, jobID string) (*rivertype.JobRow, error) {
	job, err := api.search().AuthorizePackGrabJob(ctx, tx, jobID, RequestPrincipal(ctx).UserID)
	return job, api.problem(err)
}

func (api *TVAPI) GrabSeasonPack(ctx context.Context, tx *store.Tx, job *rivertype.JobRow, candidateID string) (Reply, error) {
	reservation, err := api.search().GrabSeasonPack(ctx, tx, job, candidateID, RequestPrincipal(ctx), JobOriginMetadata)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	body, err := TVPackReservationBody(reservation)
	if err != nil {
		return Reply{}, err
	}
	return Response(http.StatusAccepted, body)
}
func (api *TVAPI) ScopeSeasonReplay(call Call, args workflow.Args) Call {
	call.IdempotencyKey, call.RequestHash = api.search().ScopeSeasonReplay(call.IdempotencyKey, call.RequestHash, args)
	return call
}

func (api *TVAPI) CreateSeasonSearch(ctx context.Context, tx *store.Tx, args workflow.Args) (Reply, error) {
	job, err := api.search().CreateSeasonSearch(ctx, tx, args)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	body := tvSeasonSearchJobBody(job)
	reply, err := Response(http.StatusAccepted, body)
	reply.Location = "/api/v1/tv/season-searches/" + body.Id
	return reply, err
}

func tvSeasonSearchJobBody(job *rivertype.JobRow) gen.TVSeasonSearchJob {
	return gen.TVSeasonSearchJob{
		Id:    strconv.FormatInt(job.ID, 10),
		State: gen.TVSeasonSearchJobState(workflow.JobState(job.State)),
	}
}

func (api *TVAPI) GetSeasonSearch(ctx context.Context, jobID string) (Reply, error) {
	job, err := api.search().ReadSeasonSearchJob(ctx, jobID, RequestPrincipal(ctx).UserID)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	body := tvSeasonSearchJobBody(job)
	if job.State == rivertype.JobStateCompleted {
		var result gen.TVSeasonRecommendations
		if err := json.Unmarshal(job.Output(), &result); err != nil {
			return Reply{}, err
		}
		body.Result = &result
	}
	return Response(http.StatusOK, body)
}

// Project the evaluator's results onto the preview contract before storing
// them in River. The projection has no upstream release or download fields.
func TVSeasonRecommendations(result evaluation.SeasonSearchResult) gen.TVSeasonRecommendations {
	type ranked struct {
		evaluate.TVSelection
		rank int
	}
	selection := make(map[string]ranked, len(result.Selection))
	for i, pick := range result.Selection {
		selection[pick.Decision.ReleaseID] = ranked{pick, i + 1}
	}
	out := gen.TVSeasonRecommendations{Indexers: make([]gen.TVSeasonIndexerResult, 0, len(result.Indexers))}
	for _, source := range result.Indexers {
		report := gen.TVSeasonIndexerResult{
			IndexerId:  uuid.MustParse(source.IndexerID),
			Outcome:    gen.TVSeasonIndexerResultOutcome(source.Outcome.Outcome),
			Count:      source.Outcome.Count,
			Candidates: make([]gen.TVSeasonCandidate, 0, len(source.Candidates)),
		}
		if source.Outcome.Reason != "" {
			report.Reason = &source.Outcome.Reason
		}
		if source.Outcome.Class != "" {
			report.ErrorClass = &source.Outcome.Class
		}
		if !source.Outcome.RetryAt.IsZero() {
			report.RetryAt = &source.Outcome.RetryAt
		}
		for _, candidate := range source.Candidates {
			decision := candidate.Decision
			pick, ranked := selection[decision.ReleaseID]
			if ranked {
				decision = pick.Decision
			}
			body := gen.TVSeasonCandidate{
				Id: decision.ReleaseID, Title: candidate.Title, Verdict: gen.TVSeasonCandidateVerdict(decision.Verdict),
				FullSeason: decision.FullSeason, Episodes: append([]int{}, decision.Episodes...), Gain: append([]int{}, decision.Gain...),
				Findings: make([]gen.EvaluationFinding, 0, len(decision.Findings)), Selected: pick.Selected, Fallback: pick.Fallback,
			}
			if ranked {
				body.Rank = &pick.rank
				body.SelectionFallback = &decision.SelectionFallback
			}
			for _, finding := range decision.Findings {
				wire := gen.EvaluationFinding{
					Stage: gen.EvaluationFindingStage(finding.Stage), Outcome: gen.EvaluationFindingOutcome(finding.Outcome), Code: string(finding.Code),
				}
				if len(finding.Params) > 0 {
					wire.Params = &finding.Params
				}
				body.Findings = append(body.Findings, wire)
			}
			report.Candidates = append(report.Candidates, body)
		}
		out.Indexers = append(out.Indexers, report)
	}
	return out
}

func (api *TVAPI) ListDownloads(ctx context.Context, call Call) (Reply, error) {
	result := gen.TVDownloads{Items: []gen.TVDownload{}, NextCursor: nullable.NewNullNullable[string]()}
	if !access.ScopeFilter(RequestPrincipal(ctx), "activity:read").Contains(access.Target{Kind: access.KindTV}) {
		return Response(http.StatusOK, result)
	}
	limit := call.Limit
	if limit < 1 || limit > 500 {
		limit = 50
	}
	const scope = "tv-downloads\x00"
	var afterID string
	if call.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(call.Cursor)
		after, found := strings.CutPrefix(string(raw), scope)
		marker, parseErr := uuid.Parse(after)
		if err != nil || !found || parseErr != nil || marker.String() != after {
			return Reply{}, &Problem{Status: http.StatusBadRequest, Code: "cursor_mismatch", Detail: "Cursor does not match this list."}
		}
		afterID = after
	}
	rows, err := api.search().ReadDownloads(ctx, afterID, limit)
	if err != nil {
		return Reply{}, err
	}
	if len(rows) > limit {
		cursor := base64.RawURLEncoding.EncodeToString([]byte(scope + rows[limit-1].ID))
		result.NextCursor = nullable.NewNullableWithValue(cursor)
		rows = rows[:limit]
	}
	for _, row := range rows {
		id, err := uuid.Parse(row.ID)
		if err != nil {
			return Reply{}, err
		}
		slot := row.Edges.Targets[0].Edges.ItemSlot
		series := slot.Edges.TitleSlot.Edges.Title
		download := gen.TVDownload{Id: id, SeriesId: strconv.FormatInt(optionalTVSeriesID(series.EntityID), 10),
			EpisodeId: strconv.FormatInt(slot.ItemID, 10), ReleaseTitle: row.ReleaseTitle,
			Phase: gen.TVDownloadPhase(row.Phase), Detail: row.Detail, Version: row.Version}
		if row.ClientID != "" {
			download.ClientId = &row.ClientID
		}
		if row.HeldClientID != "" {
			download.HeldClientId = &row.HeldClientID
		}
		result.Items = append(result.Items, download)
	}
	return Response(http.StatusOK, result)
}

func (api *TVAPI) SearchResults(ctx context.Context, call Call) (Reply, error) {
	search, err := api.search().AuthorizeSearch(ctx, call.SearchID)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	releases, err := api.search().ReadEpisodeSearchResults(ctx, search, call.IndexerID)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	bodies := SearchResultBodies(releases, search.Edges.ItemSlot.SlotDefinitionID)
	body, err := PageBody(call, "tv-search:"+search.ID+":"+call.IndexerID, bodies)
	if err != nil {
		return Reply{}, err
	}
	body["state"] = search.State
	return Response(http.StatusOK, body)
}

func (api *TVAPI) CreateEpisodeSearch(ctx context.Context, tx *store.Tx, slot *ent.ItemSlot) (Reply, error) {
	searchID, err := api.search().CreateEpisodeSearch(ctx, tx, slot, RequestMetaFrom(ctx).Principal.UserID)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	return Response(http.StatusAccepted, map[string]string{"searchId": searchID})
}

func (api *TVAPI) GrabRelease(ctx context.Context, tx *store.Tx, search *ent.TVSearch, resultID string) (Reply, error) {
	job, err := api.search().GrabRelease(ctx, tx, search, resultID, RequestPrincipal(ctx).UserID)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	return AcceptedJob(job)
}

func (api *TVAPI) RetryImport(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, id string, version int64) (Reply, error) {
	job, err := api.search().RetryImport(ctx, tx, audit, id, version, RequestPrincipal(ctx).UserID)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	return AcceptedJob(job)
}

func (api *TVAPI) AuthorizePackRetry(ctx context.Context, tx *store.Tx, id string) (*ent.Download, error) {
	row, err := api.search().AuthorizePackRetry(ctx, tx, id, RequestPrincipal(ctx).UserID)
	return row, api.problem(err)
}

func (api *TVAPI) RetryPackReservation(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, row *ent.Download, version int64) (Reply, error) {
	result, err := api.search().RetryPackReservation(ctx, tx, audit, row, version)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	return Response(http.StatusAccepted, gen.TVPackRetryAccepted{ReservationId: result.ID, Version: result.Version})
}
func optionalTVSeriesID(id *int64) int64 {
	if id != nil {
		return *id
	}
	return 0
}

func (api *TVAPI) EpisodeSearchSlot(ctx context.Context, catalog *ent.Client, series, episode string) (*ent.ItemSlot, error) {
	return api.search().EpisodeSearchSlot(ctx, catalog, series, episode)
}

func (api *TVAPI) SeasonSearchArgs(ctx context.Context, catalog *ent.Client, series, season, requester string) (workflow.Args, error) {
	return api.search().SeasonSearchArgs(ctx, catalog, series, season, requester)
}

func (api *TVAPI) AuthorizeGrab(ctx context.Context, catalog *ent.Client, id string) (*ent.TVSearch, error) {
	return api.search().AuthorizeGrab(ctx, catalog, id)
}

func (api *TVAPI) AuthorizeImportRetry(ctx context.Context, catalog *ent.Client, id string) error {
	return api.search().AuthorizeImportRetry(ctx, catalog, id)
}
