// Package request models the lifecycle of a user_request Intent (DOM-066–067).
// Callers resolve catalog membership and slot compatibility and authorize each
// operation against the current kind, library groups, and original requester.
package request

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

type Status string

const (
	Pending   Status = "pending"
	Approved  Status = "approved"
	Declined  Status = "declined"
	Withdrawn Status = "withdrawn"
)

// Scope identifies a resolved catalog target in one version slot. Exactly one
// catalog ID is positive and the unused ID is zero. Empty ChildEntityIDs means
// the whole target. IDs are local catalog IDs, independent of provider IDs.
type Scope struct {
	Kind            slotdefinition.MediaKind
	SlotID          string
	EntityID        int64
	ItemID          int64
	ChildEntityIDs  []int64
	IncludeSpecials bool
}

type Intent struct {
	scope       Scope
	requestedBy string
	status      Status
	decidedBy   string
	withdrawnBy string
}

// New creates a pending request. An upstream auto-approval decision can apply
// Approve before persisting the result.
func New(requestedBy string, scope Scope) (Intent, error) {
	if strings.TrimSpace(requestedBy) == "" {
		return Intent{}, errors.New("requester ID is required")
	}
	if err := slotdefinition.MediaKindValidator(scope.Kind); err != nil {
		return Intent{}, err
	}
	if strings.TrimSpace(scope.SlotID) == "" {
		return Intent{}, errors.New("slot ID is required")
	}
	if scope.EntityID < 0 || scope.ItemID < 0 || (scope.EntityID == 0) == (scope.ItemID == 0) {
		return Intent{}, errors.New("expected exactly one positive entity or item ID")
	}
	if scope.ItemID != 0 && len(scope.ChildEntityIDs) != 0 {
		return Intent{}, errors.New("item target cannot scope child entities")
	}
	if scope.IncludeSpecials && scope.Kind != slotdefinition.MediaKindTv {
		return Intent{}, errors.New("include specials requires TV scope")
	}
	for _, id := range scope.ChildEntityIDs {
		if id <= 0 || id == scope.EntityID {
			return Intent{}, errors.New("child entity ID must be positive and distinct from target")
		}
	}
	// Scope entities are a set of edges (DOM-066).
	scope.ChildEntityIDs = slices.Clone(scope.ChildEntityIDs)
	slices.Sort(scope.ChildEntityIDs)
	scope.ChildEntityIDs = slices.Compact(scope.ChildEntityIDs)
	return Intent{scope: scope, requestedBy: requestedBy, status: Pending}, nil
}

func (i Intent) Scope() Scope {
	s := i.scope
	s.ChildEntityIDs = slices.Clone(s.ChildEntityIDs)
	return s
}

func (i Intent) RequestedBy() string { return i.requestedBy }
func (i Intent) Status() Status      { return i.status }
func (i Intent) DecidedBy() string   { return i.decidedBy }
func (i Intent) WithdrawnBy() string { return i.withdrawnBy }

func (i Intent) Approve(actor string) (Intent, error) { return i.transition(actor, Approved) }
func (i Intent) Decline(actor string) (Intent, error) { return i.transition(actor, Declined) }
func (i Intent) Cancel(actor string) (Intent, error)  { return i.transition(actor, Withdrawn) }

func (i Intent) transition(actor string, next Status) (Intent, error) {
	if err := ValidateTransition(i.status, next, actor); err != nil {
		return i, err
	}
	if next == Withdrawn {
		i.withdrawnBy = actor
	} else {
		i.decidedBy = actor
	}
	i.status = next
	return i, nil
}

// ValidateTransition checks the same command for value and persisted intents.
func ValidateTransition(from, to Status, actor string) error {
	if strings.TrimSpace(actor) == "" {
		return errors.New("actor ID is required")
	}
	switch to {
	case Approved, Declined:
		if from == Pending {
			return nil
		}
	case Withdrawn:
		if from == Pending || from == Approved {
			return nil
		}
	}
	return fmt.Errorf("cannot transition request from %q to %q", from, to)
}
