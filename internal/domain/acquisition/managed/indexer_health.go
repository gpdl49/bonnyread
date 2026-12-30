package managed

import (
	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

var indexerBackoff = []time.Duration{0, time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute,
	time.Hour, 3 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour}

func (app *Service) RecordIndexerOutcome(ctx context.Context, tx *store.Tx, stateID int, facet string, outcome error) error {
	state, err := tx.Catalog.IndexerState.Get(ctx, stateID)
	if err != nil {
		return err
	}
	facets := state.Facets
	if facets == nil {
		facets = map[string]acquisition.FacetState{}
	}
	now := time.Now().UTC()
	before := facets[facet]
	after := before
	update := state.Update()
	if outcome == nil {
		after = acquisition.FacetState{State: "ok", LastSuccess: now}
	} else {
		var upstream *acquisition.RequestError
		if !errors.As(outcome, &upstream) {
			if !errors.Is(outcome, context.DeadlineExceeded) {
				return nil
			}
			upstream = &acquisition.RequestError{Class: "transient"}
		}
		after.Class = upstream.Class
		after.Until = upstream.RetryAt.UTC()
		if after.FailingSince.IsZero() {
			after.FailingSince = now
		}
		switch upstream.Class {
		case "auth":
			after.State = "auth_failed"
		case "definition":
			after.State = "definition_error"
		case "rate_limited":
			after.State = "disabled"
			if after.Until.IsZero() {
				after.Until = now.Add(time.Hour)
			}
			update.SetCooldownMs(max(state.CooldownMs, after.Until.UnixMilli()))
		case "budget_denied":
			after.State = "disabled"
		case "needs_user":
			// A captcha or an expired pasted cookie waits for the user
			// (ACQ-122); answering it or saving the indexer clears it.
			after.State = "needs_user"
			after.Until = time.Time{}
		case "transient", "challenge":
			after.State = "backoff"
			after.Class = "transient"
			step := min(max(after.Escalation, 0), len(indexerBackoff)-1)
			after.Until = now.Add(indexerBackoff[step])
			after.Escalation = min(step+1, len(indexerBackoff)-1)
		default:
			// Local spacing and an unavailable release do not disable a facet.
			return nil
		}
	}
	facets[facet] = after
	if err := update.SetFacets(facets).Exec(ctx); err != nil {
		return err
	}
	if before.State == after.State && before.Class == after.Class {
		return nil
	}
	return tx.Publish(ctx, "health", "acquisition.indexer_health", map[string]any{
		"type": "acquisition.indexer_health", "indexer": state.IndexerID, "facet": facet,
		"from": before.State, "to": after.State, "class": after.Class,
	})
}

func IndexerFacetBlocked(state acquisition.FacetState, now time.Time) bool {
	return state.State == "auth_failed" || state.State == "definition_error" || state.State == "needs_user" ||
		(state.Class != "budget_denied" && state.Until.After(now))
}

type indexerHealthCheck struct{ app *Service }

func (indexerHealthCheck) ID() string              { return "indexer" }
func (indexerHealthCheck) Scope() health.Scope     { return health.ScopeCluster }
func (indexerHealthCheck) Interval() time.Duration { return time.Minute }
func (indexerHealthCheck) Triggers() []string {
	return []string{"acquisition.indexer_health", "acquisition.rss_gap", "indexer.changed"}
}

func (check indexerHealthCheck) Run(ctx context.Context) ([]health.Issue, error) {
	rows, err := check.app.store.Catalog.IndexerState.Query().All(ctx)
	if err != nil {
		return nil, err
	}
	var issues []health.Issue
	now := time.Now()
	for _, row := range rows {
		for facet, state := range row.Facets {
			// A connecting IRC facet is covered by the network check, which
			// waits out a grace period (irc.go).
			if state.State == "ok" || (state.Class == "budget_denied" && !state.Until.After(now)) ||
				(facet == "irc" && state.State == "connecting") {
				continue
			}
			severity := health.SeverityWarning
			if !state.FailingSince.IsZero() && now.Sub(state.FailingSince) >= 6*time.Hour {
				severity = health.SeverityError
			}
			issues = append(issues, health.Issue{Code: "indexer_facet_unavailable", Severity: severity,
				Subject: row.IndexerID + ":" + facet,
				Args:    map[string]any{"indexerId": row.IndexerID, "facet": facet, "class": state.Class}})
		}
		if row.RssGap {
			issues = append(issues, health.Issue{Code: "indexer_rss_gap", Severity: health.SeverityWarning,
				Subject: row.IndexerID, Args: map[string]any{"indexerId": row.IndexerID}})
		}
	}
	return issues, nil
}

func (app *Service) IndexerHealth() health.Check { return indexerHealthCheck{app: app} }
