package evaluation

import (
	"context"
	"maps"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
)

// FallbackTTL expires Fallback holds (EVL-079). GrabDecision rows are
// kept for decisionRetention and pruned by the evaluation.history
// housekeeper (EVL-099).
const FallbackTTL = 24 * time.Hour

// Bonnyread reason codes recorded on automatic grab decisions, additive
// under EVL-111.
const (
	// DownloadExists: a Download for the same release already exists for
	// the movie (a terminal Download that was not blocklisted).
	DownloadExists = "DownloadExists"
	// UntrustedNZBOrigin mirrors the search verdict reason: the release has
	// no NZB link on the indexer's origin.
	UntrustedNZBOrigin = "untrusted_nzb_origin"
)

func DelayParams(d evaluate.Decision) map[string]any {
	for _, f := range d.Findings {
		if f.Code == evaluate.Availability && f.Outcome == evaluate.Defer {
			params := maps.Clone(f.Params)
			params["code"] = string(f.Code)
			return params
		}
	}
	for _, f := range d.Findings {
		if f.Code == evaluate.Delay && f.Outcome == evaluate.Defer {
			return map[string]any{"code": string(evaluate.Delay), "until": f.Params["until"],
				"protocol": f.Params["protocol"], "delaySeconds": f.Params["delaySeconds"]}
		}
	}
	return nil
}

func DeleteHold(ctx context.Context, tx *store.Tx, hold *ent.PendingGrab) error {
	if hold == nil {
		return nil
	}
	err := tx.Catalog.PendingGrab.DeleteOneID(hold.ID).Exec(ctx)
	if ent.IsNotFound(err) {
		return nil
	}
	return err
}

// GrabHold records an otherwise accepted candidate's temporary admission
// failure. Delay and availability use the same durable resolve worker.
type GrabHold struct {
	Reason    pendinggrab.Reason
	Code      string
	Due       time.Time
	ExpiresAt time.Time
}

func (h *GrabHold) Error() string { return h.Code }

func ClientHold(now time.Time, code string, prior *ent.PendingGrab) *GrabHold {
	delay := time.Minute
	if prior != nil && prior.Reason == pendinggrab.ReasonClientUnavailable {
		delay = min(2*prior.DueAt.Sub(prior.UpdatedAt), time.Hour)
		delay = max(delay, time.Minute)
	}
	return &GrabHold{Reason: pendinggrab.ReasonClientUnavailable, Code: code, Due: now.Add(delay)}
}

func BudgetHold(reset time.Time) *GrabHold {
	return &GrabHold{Reason: pendinggrab.ReasonGrabBudget, Code: "GrabBudget", Due: reset}
}

// LimitLifetime keeps temporary failures from renewing an RSS release's
// hold indefinitely. Resolve wakes at expiry if the condition lasts longer.
func (h *GrabHold) LimitLifetime(firstSeen time.Time) {
	h.ExpiresAt = firstSeen.Add(FallbackTTL)
	if h.Due.After(h.ExpiresAt) {
		h.Due = h.ExpiresAt
	}
}

func (h *GrabHold) Defer(d evaluate.Decision) evaluate.Decision {
	d.Verdict, d.Until = evaluate.Deferred, h.Due
	d.Findings = append(d.Findings, evaluate.Finding{Stage: evaluate.StageSelection,
		Code: evaluate.Code(h.Code), Outcome: evaluate.Defer, Params: h.Params()})
	return d
}

func (h *GrabHold) Params() map[string]any {
	return map[string]any{"code": h.Code, "until": h.Due}
}
