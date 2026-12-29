// Package library holds the library's "why is this here" rules: Intents
// (DOM-065 to DOM-072), import lists, exclusions and retraction (DOM-094 to
// DOM-097). Storage lives in internal/platform/store; this package only decides.
package library

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Origin says which add path created an Intent (DOM-065).
type Origin string

const (
	OriginManual      Origin = "manual"
	OriginUserRequest Origin = "user_request"
	OriginImportList  Origin = "import_list"
	OriginWatchlist   Origin = "watchlist"
	OriginFollow      Origin = "follow"
	OriginDiskImport  Origin = "disk_import"
)

// Status is an Intent's lifecycle state (DOM-067). There is no failed state.
type Status string

const (
	StatusPending   Status = "pending"
	StatusApproved  Status = "approved"
	StatusDeclined  Status = "declined"
	StatusWithdrawn Status = "withdrawn"
)

// Active reports whether an intent in this state keeps its Title wanted:
// a Title with no active intent shows in the "no active intent" filter
// (DOM-052).
func (s Status) Active() bool { return s == StatusPending || s == StatusApproved }

// ErrTransition reports a status change that DOM-067 does not allow.
var ErrTransition = errors.New("intent status transition not allowed")

// ValidateTransition allows pending → approved | declined and
// pending | approved → withdrawn (DOM-067). Re-activation of a withdrawn
// list intent (DOM-069) is not a transition: see Reactivate.
func ValidateTransition(from, to Status) error {
	switch {
	case from == StatusPending && (to == StatusApproved || to == StatusDeclined):
		return nil
	case (from == StatusPending || from == StatusApproved) && to == StatusWithdrawn:
		return nil
	}
	return fmt.Errorf("%w: %q to %q", ErrTransition, from, to)
}

// InitialStatus is the status an Intent starts in (DOM-065). manualApproval
// applies to import lists with approval=manual (DOM-095); watchlists follow
// the user_request rule and start pending unless autoApproved.
func InitialStatus(origin Origin, manualApproval, autoApproved bool) (Status, error) {
	switch origin {
	case OriginManual, OriginFollow, OriginDiskImport:
		return StatusApproved, nil
	case OriginImportList:
		if manualApproval {
			return StatusPending, nil
		}
		return StatusApproved, nil
	case OriginUserRequest, OriginWatchlist:
		if autoApproved {
			return StatusApproved, nil
		}
		return StatusPending, nil
	}
	return "", fmt.Errorf("unknown intent origin %q", origin)
}

// Reactivate is the status a re-appearing list entry gives its withdrawn
// intent (DOM-069): the status a new intent would start in. A declined
// intent stays declined, so a decision is never overturned by a list.
func Reactivate(current, initial Status) Status {
	if current == StatusWithdrawn {
		return initial
	}
	return current
}

// TargetKey is the stored "e:<id>" or "i:<id>" key of an intent target.
func TargetKey(entityID, itemID int64) (string, error) {
	switch {
	case entityID > 0 && itemID == 0:
		return "e:" + strconv.FormatInt(entityID, 10), nil
	case itemID > 0 && entityID == 0:
		return "i:" + strconv.FormatInt(itemID, 10), nil
	}
	return "", errors.New("an intent targets exactly one positive entity or item ID")
}

// EntityTargetKey is TargetKey for a known entity.
func EntityTargetKey(entityID int64) string { return "e:" + strconv.FormatInt(entityID, 10) }

// ItemTargetKey is TargetKey for a known item.
func ItemTargetKey(itemID int64) string { return "i:" + strconv.FormatInt(itemID, 10) }

// ParseTargetKey inverts TargetKey.
func ParseTargetKey(key string) (entityID, itemID int64, err error) {
	kind, raw, ok := strings.Cut(key, ":")
	id, perr := strconv.ParseInt(raw, 10, 64)
	if !ok || perr != nil || id <= 0 {
		return 0, 0, fmt.Errorf("invalid intent target key %q", key)
	}
	switch kind {
	case "e":
		return id, 0, nil
	case "i":
		return 0, id, nil
	}
	return 0, 0, fmt.Errorf("invalid intent target key %q", key)
}
