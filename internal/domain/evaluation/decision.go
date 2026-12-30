package evaluation

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const DecisionRetention = 7 * 24 * time.Hour

func Generation(ctx context.Context, client *ent.Client, topics ...string) (int64, error) {
	ids, err := client.Event.Query().Where(event.TopicIn(topics...)).Order(ent.Desc(event.FieldID)).Limit(1).IDs(ctx)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	return int64(ids[0]), nil
}

// WriteReleaseDecision shares a transaction with the inline verdict or grab.
func WriteReleaseDecision(ctx context.Context, tx *store.Tx, itemID int64, slot, releaseKey string, source releasedecision.Source, indexerID string, release model.Release, downloadID *string) error {
	if !release.Matched {
		return nil
	}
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
		gain = append(gain, int(itemID))
	}
	if downloadID != nil {
		verdict = releasedecision.VerdictGrabbed
	}
	return tx.Catalog.ReleaseDecision.Create().SetReleaseKey(releaseKey).SetIndexerID(indexerID).
		SetTitle(release.Title).SetTargetKind(releasedecision.TargetKindSlot).SetItemID(itemID).SetSlot(slot).
		SetItemIds([]int{int(itemID)}).SetGainItemIds(gain).SetVerdict(verdict).SetCodes(codes).SetParams(findings).
		SetRankKey(rankKey).SetProfileGen(release.ProfileGeneration).SetLibraryGen(release.LibraryGeneration).
		SetNillableDownloadID(downloadID).SetSource(source).Exec(ctx)
}

// ListReleaseDecisions returns the newest retained decisions for a slot.
func ListReleaseDecisions(ctx context.Context, client *ent.Client, itemID, afterID int64, limit int) ([]*ent.ReleaseDecision, error) {
	query := client.ReleaseDecision.Query().
		Where(releasedecision.ItemIDEQ(itemID), releasedecision.CreatedAtGT(time.Now().UTC().Add(-DecisionRetention))).
		Order(ent.Desc(releasedecision.FieldID)).Limit(limit)
	if afterID > 0 {
		query.Where(releasedecision.IDLT(afterID))
	}
	return query.All(ctx)
}
