package profiles

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// The profile notifications (07-profiles PRF-109). Each is published in the
// transaction that records its cause: a blocked update with its pull record,
// once per blocked spell; a failed or unknown publish with its event; and
// one aggregate conflict notification per pull that left new conflicts.
// Only pulls create conflicts, so user writes publish none. The data holds
// names and codes, never error text, which can quote repository content.

type notificationProfileData struct {
	Commit       *string `json:"commit,omitempty"`
	Conflicts    *int    `json:"conflicts,omitempty"`
	DatabaseId   string  `json:"databaseId"`
	DatabaseName string  `json:"databaseName"`
	EntityId     *string `json:"entityId,omitempty"`
	EntityKind   *string `json:"entityKind,omitempty"`
	EntityName   *string `json:"entityName,omitempty"`
	File         *string `json:"file,omitempty"`
	Outcome      *string `json:"outcome,omitempty"`
	Reason       *string `json:"reason,omitempty"`
	Stage        *string `json:"stage,omitempty"`
}

func publishProfileNotification(ctx context.Context, tx *store.Tx, kind string, database *ent.PcdDatabase,
	actor contract.Actor, severity string, data notificationProfileData,
) error {
	id := strconv.FormatInt(database.ID, 10)
	data.DatabaseId, data.DatabaseName = id, database.Name
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return tx.Publish(ctx, "notifications", kind, contract.Source{
		Actor: actor, Subject: contract.Subject{Kind: ProfileDatabaseTarget, ID: id}, Severity: severity, Data: payload,
	})
}

func pcdSyncActor() contract.Actor { return contract.Actor{Type: "system", ID: SyncArgs{}.Kind()} }

// notifyUpdateBlocked is the OnBlocked hook of a pull failure. A failing op
// names its file; any other block is the compatibility gate (PRF-004..006).
func notifyUpdateBlocked(failure pcdstore.PcdPullFailure) func(context.Context, *store.Tx, *ent.PcdDatabase) error {
	return func(ctx context.Context, tx *store.Tx, database *ent.PcdDatabase) error {
		reason := "incompatible"
		data := notificationProfileData{Commit: optional(failure.Target), File: optional(failure.File)}
		if failure.File != "" {
			reason = "operation_failed"
		}
		data.Reason = &reason
		return publishProfileNotification(ctx, tx, contract.ProfileUpdateBlocked, database, pcdSyncActor(), "error", data)
	}
}

func notifyConflictsPending(ctx context.Context, tx *store.Tx, database *ent.PcdDatabase, conflicts pcdstore.PcdNewConflicts) error {
	data := notificationProfileData{Commit: optional(conflicts.Commit), Conflicts: &conflicts.Count}
	if e := conflicts.Entity; e != nil {
		data.EntityId = optional(strconv.FormatInt(e.ID, 10))
		data.EntityKind, data.EntityName = optional(string(e.Kind)), optional(e.Name)
	}
	return publishProfileNotification(ctx, tx, contract.ProfileConflictPending, database, pcdSyncActor(), "warning", data)
}

// NotifyPublishFailed is the hook of a recorded publish failure. actorID is
// the user who asked to publish, when known.
func NotifyPublishFailed(actorID, stage, outcome string) func(context.Context, *store.Tx, *ent.PcdDatabase) error {
	return func(ctx context.Context, tx *store.Tx, database *ent.PcdDatabase) error {
		actor := contract.Actor{Type: "system", ID: PublishArgs{}.Kind()}
		if actorID != "" {
			actor = contract.Actor{Type: "user", ID: actorID}
		}
		return publishProfileNotification(ctx, tx, contract.ProfilePublishFailed, database, actor, "error",
			notificationProfileData{Stage: &stage, Outcome: &outcome})
	}
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
