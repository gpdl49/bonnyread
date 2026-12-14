package health

import (
	"context"
	"fmt"
	"time"

	"github.com/gpdl49/bonnyread/internal/store"
)

// Runner executes one check and persists results.
type Runner struct {
	Store    *store.Store
	NodeID   string
	Checks   map[string]Check
	Now      func() time.Time
	OnQueued func(checkID string)
}

func (runner *Runner) RunCheck(ctx context.Context, checkID string) error {
	check := runner.Checks[checkID]
	if check == nil {
		return fmt.Errorf("unknown health check %q", checkID)
	}
	issues, err := check.Run(ctx)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	if runner.Now != nil {
		now = runner.Now().UTC()
	}
	var nodeID *string
	if check.Scope() == ScopeNode {
		nodeID = &runner.NodeID
	}
	return runner.Store.Transact(ctx, func(tx *store.Tx) error {
		events, err := Apply(ctx, tx, checkID, nodeID, issues, now)
		if err != nil {
			return err
		}
		return publishTransitions(ctx, tx, events)
	})
}