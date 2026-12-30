package nzbfast

// DetailEncrypted is a confirmed password lock on the managed item.
const DetailEncrypted = "encrypted"

// Observation describes the newest complete queue and history reads. A ready
// result still needs root-scoped storage validation before import.
type Observation struct {
	Phase    string
	Detail   string
	ClientID string
	HeldID   string
	Storage  string
}

// HasExactMarker reports a unique observed original with matching marker and
// known ID, if one was supplied. An unresolved hold is not the original.
func (o Observation) HasExactMarker() bool {
	if o.ClientID == "" {
		return false
	}
	switch o.Phase {
	case "downloading", "failed", "import_blocked", "importing":
		return true
	default:
		return false
	}
}

func Reconcile(marker, knownID string, queue, history []Row) Observation {
	unknown := Observation{Phase: "submission_unknown", Detail: "marker_absent", ClientID: knownID}
	exact := make(map[string]Row)
	var held []Row
	for _, row := range queue {
		if row.ID == knownID && row.Name != marker {
			unknown.Detail = "client_identity_changed"
			return unknown
		}
		if row.Name == marker {
			if row.HeldFor != "" {
				held = append(held, row)
			} else {
				exact[row.ID] = row
			}
		}
	}
	finished := make(map[string]Row)
	for _, row := range history {
		if row.ID == knownID && row.Name != marker {
			unknown.Detail = "client_identity_changed"
			return unknown
		}
		if row.Name != marker {
			continue
		}
		if existing, ok := finished[row.ID]; ok && !sameHistory(existing, row) {
			unknown.Detail = "conflicting_history"
			return unknown
		}
		finished[row.ID] = row
	}
	if len(exact)+len(finished) > 1 {
		unknown.Detail = "ambiguous_marker"
		return unknown
	}

	for _, duplicate := range held {
		_, queuedOriginal := exact[duplicate.HeldFor]
		_, completedOriginal := finished[duplicate.HeldFor]
		if !queuedOriginal && !completedOriginal {
			return Observation{Phase: "duplicate_held", Detail: "external_or_unresolved_original", ClientID: knownID, HeldID: duplicate.ID}
		}
		if knownID == duplicate.ID {
			knownID = duplicate.HeldFor
		}
	}
	for id := range exact {
		if knownID != "" && knownID != id {
			unknown.Detail = "client_identity_changed"
			return unknown
		}
		// NZBFast's in-stream probe can raise password_needed before a
		// working password arrives. Only parked history confirms a lock.
		result := Observation{Phase: "downloading", Detail: "queue_observed", ClientID: id}
		if len(held) > 0 {
			result.HeldID = held[0].ID
		}
		return result
	}
	for id, row := range finished {
		if knownID != "" && knownID != id {
			unknown.Detail = "client_identity_changed"
			return unknown
		}
		result := historyObservation(row)
		if len(held) > 0 {
			result.HeldID = held[0].ID
		}
		return result
	}
	return unknown
}

func sameHistory(left, right Row) bool {
	return left.Status == right.Status && historyObservation(left) == historyObservation(right)
}

func historyObservation(row Row) Observation {
	observed := Observation{ClientID: row.ID}
	switch {
	case retryPending(row):
		observed.Phase, observed.Detail = "downloading", "native_retry_pending"
	// v1.11.0 parks locks as Failed, while older history can say Completed.
	// fail_action=password is the typed rendering of the same flag on failed rows.
	case row.PasswordRequired != nil && *row.PasswordRequired || row.PasswordRequired == nil && row.Status == "Failed" && row.FailAction == "password":
		observed.Phase, observed.Detail = "failed", DetailEncrypted
	case row.Status == "Failed":
		observed.Phase, observed.Detail = "failed", "native_failed"
	case row.Status == "Moving" || row.MovePending != nil && *row.MovePending:
		observed.Phase, observed.Detail = "downloading", "move_pending"
	case row.UnpackBlockedBy != nil && *row.UnpackBlockedBy != "":
		observed.Phase, observed.Detail = "import_blocked", "unpack_blocked"
	case row.MoveFailed != nil && *row.MoveFailed != "" || row.MoveSplit != nil && *row.MoveSplit != "":
		observed.Phase, observed.Detail = "import_blocked", "move_failed"
	case row.Status != "Completed":
		observed.Phase, observed.Detail = "downloading", "history_unsettled"
	case row.MovePending == nil || row.MoveFailed == nil || row.MoveSplit == nil || row.PasswordRequired == nil ||
		row.UnpackBlockedBy == nil || row.Storage == nil || *row.Storage == "" || len(row.RetryAt) == 0:
		observed.Phase, observed.Detail = "import_blocked", "incomplete_history"
	default:
		observed.Phase, observed.Detail = "importing", "history_settled"
		observed.Storage = *row.Storage
	}
	return observed
}
