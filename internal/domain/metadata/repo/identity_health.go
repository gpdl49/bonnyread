package repo

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/healthissue"
)

const (
	IdentityCheckID = "metadata_identity"
	RemovedUpstream = "metadata.removed_upstream"
	MergeBlocked    = "metadata.merge_blocked"
)

func IdentitySubject(id *ent.ExternalID) string {
	return id.Provider + ":" + id.Namespace + ":" + strconv.FormatInt(OwnerID(id), 10)
}

// ResolveLibraryIdentityIssues closes issues attached to holdings that the
// user removed. The provider identities still belong to the catalogue.
func ResolveLibraryIdentityIssues(ctx context.Context, tx *store.Tx, items, entities []int64, at time.Time) error {
	ids, err := tx.Catalog.ExternalID.Query().Where(externalid.Or(
		externalid.ItemIDIn(items...), externalid.EntityIDIn(entities...),
	)).All(ctx)
	if err != nil {
		return err
	}
	seen := make(map[string]bool)
	var subjects []string
	for _, id := range ids {
		subject := IdentitySubject(id)
		if !seen[subject] {
			seen[subject] = true
			subjects = append(subjects, subject)
		}
	}
	for chunk := range slices.Chunk(subjects, inChunk) {
		issues, err := tx.Catalog.HealthIssue.Query().Where(healthissue.CheckIDEQ(IdentityCheckID),
			healthissue.CodeIn(RemovedUpstream, MergeBlocked), healthissue.SubjectIn(chunk...),
			healthissue.ResolvedAtIsNil()).All(ctx)
		if err != nil {
			return err
		}
		for _, issue := range issues {
			if err := IdentityIssue(ctx, tx, issue.Code, issue.Subject, nil, at); err != nil {
				return err
			}
		}
	}
	return nil
}

// IdentityIssue updates a single event-driven issue. A nil payload resolves it.
func IdentityIssue(ctx context.Context, tx *store.Tx, code, subject string, args any, at time.Time) error {
	existing, err := tx.Catalog.HealthIssue.Query().Where(healthissue.CheckIDEQ(IdentityCheckID),
		healthissue.CodeEQ(code), healthissue.SubjectEQ(subject), healthissue.ResolvedAtIsNil()).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return err
	}
	var event string
	if args == nil {
		if existing == nil {
			return nil
		}
		if err := existing.Update().SetResolvedAt(at).Exec(ctx); err != nil {
			return err
		}
		event = health.EventRestored
	} else {
		payload, err := json.Marshal(args)
		if err != nil {
			return err
		}
		if existing != nil {
			return existing.Update().SetArgs(payload).SetLastSeen(at).Exec(ctx)
		}
		existing, err = tx.Catalog.HealthIssue.Create().SetCheckID(IdentityCheckID).
			SetCode(code).SetSubject(subject).SetSeverity(healthissue.SeverityWarning).SetArgs(payload).
			SetFirstSeen(at).SetLastSeen(at).Save(ctx)
		if err != nil {
			return err
		}
		event = health.EventFailed
	}
	return tx.Publish(ctx, health.EventTopic, event, health.Event{Type: event, ID: strconv.Itoa(existing.ID),
		CheckID: IdentityCheckID, Code: code, Severity: health.SeverityWarning, Subject: subject})
}
