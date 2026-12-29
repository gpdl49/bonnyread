package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const decisionRetention = 7 * 24 * time.Hour

func evaluationGeneration(ctx context.Context, client *ent.Client, topics ...string) (int64, error) {
	ids, err := client.Event.Query().Where(event.TopicIn(topics...)).Order(ent.Desc(event.FieldID)).Limit(1).IDs(ctx)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	return int64(ids[0]), nil
}

func writeReleaseDecisions(ctx context.Context, tx *store.Tx, movie *store.Movie, source releasedecision.Source, indexerID string, releases []model.Release) error {
	for _, release := range releases {
		if err := writeReleaseDecision(ctx, tx, movie, source, indexerID, release, nil); err != nil {
			return err
		}
	}
	return nil
}

// writeReleaseDecision shares a transaction with the inline verdict or grab.
func writeReleaseDecision(ctx context.Context, tx *store.Tx, movie *store.Movie, source releasedecision.Source, indexerID string, release model.Release, downloadID *string) error {
	if !release.Matched {
		return nil
	}
	identity := identityOf(release.ID, indexerID)
	findings := []model.EvaluationFinding{}
	codes := []string{}
	verdict := releasedecision.VerdictReject
	gain := []int{}
	var rankKey []byte
	if decision := release.Evaluation; decision != nil {
		findings = append(findings, decision.Findings...)
		var err error
		rankKey, err = json.Marshal(decision.RankKey)
		if err != nil {
			return err
		}
	}
	for _, finding := range findings {
		if !slices.Contains(codes, finding.Code) {
			codes = append(codes, finding.Code)
		}
	}
	for _, reason := range release.Reasons {
		if !slices.Contains(codes, reason) {
			codes = append(codes, reason)
			findings = append(findings, model.EvaluationFinding{Stage: string(evaluate.StageProfile), Code: reason, Outcome: string(evaluate.Fail)})
		}
	}
	if release.Accepted {
		verdict = releasedecision.VerdictAccept
		gain = append(gain, int(movie.ID))
	}
	if downloadID != nil {
		verdict = releasedecision.VerdictGrabbed
	}
	return tx.Catalog.ReleaseDecision.Create().SetReleaseKey(identity.key).SetIndexerID(identity.indexer).
		SetTitle(release.Title).SetTargetKind(releasedecision.TargetKindSlot).SetItemID(movie.ID).SetSlot(movie.Slot).
		SetItemIds([]int{int(movie.ID)}).SetGainItemIds(gain).SetVerdict(verdict).SetCodes(codes).SetParams(findings).
		SetRankKey(rankKey).SetProfileGen(release.ProfileGeneration).SetLibraryGen(release.LibraryGeneration).
		SetNillableDownloadID(downloadID).SetSource(source).Exec(ctx)
}

func (app *App) ListReleaseDecisions(ctx context.Context, itemID string, params gen.ListReleaseDecisionsParams) (gen.ReleaseDecisionPage, error) {
	body := gen.ReleaseDecisionPage{Items: []gen.ReleaseDecision{}, NextCursor: nullable.NewNullNullable[string]()}
	id, err := strconv.ParseInt(itemID, 10, 64)
	if err != nil || id <= 0 {
		return body, problem(http.StatusNotFound, "not_found", "Movie not found")
	}
	movie, err := store.MovieByID(ctx, app.store.Catalog, id)
	if err != nil {
		return body, notFound(err, "Movie not found")
	}
	if err := authorizeMovie(ctx, app.store.Catalog, "library:read", movie); err != nil {
		return body, app.recordScopeDenied(ctx, err)
	}
	limit := valueOf(params.Limit)
	if limit < 1 || limit > 500 {
		limit = 50
	}
	query := app.store.Catalog.ReleaseDecision.Query().
		Where(releasedecision.ItemIDEQ(movie.ID), releasedecision.CreatedAtGT(time.Now().UTC().Add(-decisionRetention))).
		Order(ent.Desc(releasedecision.FieldID)).Limit(limit + 1)
	prefix := fmt.Sprintf("release-decisions:%d:", id)
	if params.Cursor != nil {
		raw, decodeErr := base64.RawURLEncoding.DecodeString(*params.Cursor)
		rest, matches := strings.CutPrefix(string(raw), prefix)
		after, parseErr := strconv.ParseInt(rest, 10, 64)
		if decodeErr != nil || !matches || parseErr != nil || after <= 0 {
			return body, problem(http.StatusBadRequest, "cursor_mismatch", "Cursor does not match this movie's decisions")
		}
		query.Where(releasedecision.IDLT(after))
	}
	rows, err := query.All(ctx)
	if err != nil {
		return body, err
	}
	if len(rows) > limit {
		rows = rows[:limit]
		token := base64.RawURLEncoding.EncodeToString([]byte(prefix + strconv.FormatInt(rows[len(rows)-1].ID, 10)))
		body.NextCursor = nullable.NewNullableWithValue(token)
	}
	for _, row := range rows {
		findings := make([]gen.EvaluationFinding, 0, len(row.Params))
		for _, finding := range row.Params {
			f := gen.EvaluationFinding{Code: finding.Code, Stage: gen.EvaluationFindingStage(finding.Stage),
				Outcome: gen.EvaluationFindingOutcome(finding.Outcome)}
			if len(finding.Params) != 0 {
				f.Params = &finding.Params
			}
			findings = append(findings, f)
		}
		body.Items = append(body.Items, gen.ReleaseDecision{
			Id: row.ID, ReleaseKey: row.ReleaseKey, IndexerId: row.IndexerID, Title: row.Title, Slot: row.Slot,
			ItemIds: decisionItemIDs(row.ItemIds), GainItemIds: decisionItemIDs(row.GainItemIds),
			Verdict: gen.ReleaseDecisionVerdict(row.Verdict), Codes: row.Codes, Findings: findings, ProfileGeneration: row.ProfileGen,
			LibraryGeneration: row.LibraryGen, DownloadId: row.DownloadID, Source: gen.ReleaseDecisionSource(row.Source), CreatedAt: row.CreatedAt,
		})
	}
	return body, nil
}

func decisionItemIDs(ids []int) []string {
	result := make([]string, 0, len(ids))
	for _, id := range ids {
		result = append(result, strconv.Itoa(id))
	}
	return result
}
