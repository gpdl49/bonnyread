package repo

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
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
