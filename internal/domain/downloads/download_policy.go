package downloads

import (
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/metainfo"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
)

// The policy evaluation hook (05-downloads §8). Each per-download
// observation job (movie and TV, torrent and NZBFast) calls
// applyDownloadPolicy after a complete observation: it advances the
// condition clocks (DLD-051), evaluates the policies in scope (DLD-056) and
// performs or simulates their actions (DLD-057, DLD-060), all in the job's
// fenced transaction. A fail decision is returned to the caller, which
// records the phase change through its usual path; the failure handler then
// reads the decision's options from the policy_fail DownloadEvent.

// Scope client identifiers (DownloadPolicyScope.clientIds).
const (
	PolicyClientTorrent = "torrent"
	PolicyClientNZBFast = "nzbfast"
)

// policySubject is what the evaluator needs to know about the client that
// holds a download.
type PolicySubject struct {
	Caps dlclient.Caps
	// ClientID is the scope client id; PollID the clientSnapshots key of
	// the client-wide poll, if it has one.
	ClientID, PollID string
	MediaKind        string
	Blackhole        bool
	stopper          dlclient.Stopper
	labeler          dlclient.Labeler
	reannouncer      dlclient.Reannouncer
	connectivity     func(context.Context) (bool, error)
}

func TorrentPolicySubject(adapter dlclient.TorrentAdapter, MediaKind string) PolicySubject {
	subject := PolicySubject{Caps: adapter.Caps(), ClientID: PolicyClientTorrent, PollID: torrenttransport.MovieClientID,
		MediaKind: MediaKind, Blackhole: adapter.Kind == dlclient.Blackhole}
	if status, ok := adapter.Connectivity(); ok {
		subject.connectivity = status.TorrentDisconnected
	}
	// The adapter implements every optional interface; Caps says which ones
	// the transport behind it supports (DLD-017, DLD-018).
	if subject.Caps.Stop {
		subject.stopper = adapter
	}
	if subject.Caps.Labels == dlclient.LabelTags {
		subject.labeler = adapter
	}
	if subject.Caps.Reannounce {
		subject.reannouncer = adapter
	}
	return subject
}

func NZBFastPolicySubject(MediaKind string) PolicySubject {
	// NZBFast's health poll marks it degraded while unreachable (DLD-053).
	return PolicySubject{Caps: dlclient.NZBFastAdapter{}.Caps(), ClientID: PolicyClientNZBFast, PollID: torrenttransport.NZBFastClientID, MediaKind: MediaKind}
}

// policyFailure is a real fail decision for the caller to record.
type PolicyFailure struct {
	condition policy.Condition
	options   policy.ActionParams
}

// detail is the Download detail code of the failure: the condition.
func (f *PolicyFailure) Detail() string { return string(f.condition) }

func clocksOf(row *ent.Download) policy.Clocks {
	clocks := policy.Clocks{NoProgress: row.NoProgressSeconds, ProgressMark: row.ProgressMarkBytes, Metadata: row.MetadataSeconds,
		Slow: row.SlowSeconds, SlowETA: row.SlowEtaSeconds, Unregistered: row.UnregisteredSeconds, NoSeeders: row.NoSeedersSeconds}
	if len(row.SpeedWindow) > 0 {
		_ = json.Unmarshal(row.SpeedWindow, &clocks.Speed)
	}
	return clocks
}

func episodesOf(row *ent.Download) policy.Episodes {
	out := policy.Episodes{}
	for _, condition := range row.PolicyEpisodes {
		out[policy.Condition(condition)] = true
	}
	return out
}

func episodeList(episodes policy.Episodes) []string {
	out := make([]string, 0, len(episodes))
	for condition, fired := range episodes {
		if fired {
			out = append(out, string(condition))
		}
	}
	slices.Sort(out)
	return out
}

func PolicyDownload(row *ent.Download, subject PolicySubject, obs *dlclient.Observation) (policy.Download, float64) {
	private := row.Private
	var size int64
	if row.ReleaseSizeBytes != nil {
		size = *row.ReleaseSizeBytes
	}
	var completion float64
	if obs != nil {
		private = MergePrivate(row.Private, obs.Private)
		if size == 0 {
			size = obs.Total
		}
		if obs.Progress != nil {
			completion = *obs.Progress * 100
		}
	}
	d := policy.Download{Protocol: subject.Caps.Protocol, Private: private, ClientID: subject.ClientID,
		Blackhole: subject.Blackhole, MediaKind: subject.MediaKind, Size: size, Rates: subject.Caps.Rates}
	if row.IndexerID != nil {
		d.IndexerID = *row.IndexerID
	}
	return d, completion
}

// The reannounce loop of DLD-102: a private torrent its tracker reports
// unregistered within reannounceWindow of the grab is reannounced every
// reannounceInterval, up to reannounceLimit times, before the unregistered
// clock may run. The loop state is persisted on the Download; the
// observation poll (observationDelay) drives it, so nothing is timed in
// memory.
var (
	reannounceWindow   = 10 * time.Minute
	ReannounceInterval = 7 * time.Second
	ReannounceLimit    = int64(50)
	// reannounceGap is how stale the last attempt may be for the loop to
	// continue past reannounceWindow.
	reannounceGap = 30 * time.Second
)

type reannounceStep struct {
	attempts int64
	at       *time.Time
	// holding is true while the loop runs: the unregistered clock is held.
	holding bool
	// fire asks for a reannounce job in the observation's transaction.
	fire bool
}

// advanceReannounce defers the existing retry window by the unobserved
// portion of this step. Persisting the adjusted time keeps the remaining
// delay intact across worker restarts.
func advanceReannounce(row *ent.Download, subject PolicySubject, obs *dlclient.Observation,
	now time.Time, elapsed time.Duration, healthState policy.Health) reannounceStep {
	step := reannounceStep{attempts: row.ReannounceAttempts, at: row.ReannouncedAt}
	if step.at != nil && row.ObservedAt != nil && step.at.Before(now) {
		at := step.at.Add(max(now.Sub(*row.ObservedAt)-elapsed, 0))
		step.at = &at
	}
	if healthState.Degraded() {
		return step
	}
	return reannounce(row, subject, obs, now, step)
}

// reannounce advances the loop by one observation.
func reannounce(row *ent.Download, subject PolicySubject, obs *dlclient.Observation, now time.Time, step reannounceStep) reannounceStep {
	private := MergePrivate(row.Private, obs.Private)
	if subject.reannouncer == nil || row.ClientID == "" || private == nil || !*private ||
		obs.Tracker != dlclient.TrackerUnregistered || step.attempts >= ReannounceLimit {
		return step
	}
	fresh := row.CreatedAt != nil && now.Sub(*row.CreatedAt) <= reannounceWindow
	running := step.at != nil && now.Sub(*step.at) <= reannounceGap
	if !fresh && !running {
		return step
	}
	if step.at == nil || now.Sub(*step.at) >= ReannounceInterval {
		// The reannounce runs as a client job (DLD-119). Its attempt counts
		// whether or not the client accepts it, so a client that rejects
		// reannounces cannot hold the clock forever.
		step.fire = true
		step.attempts++
		at := now
		step.at = &at
	}
	// The loop ends with its last attempt.
	step.holding = step.attempts < ReannounceLimit || (step.at != nil && now.Sub(*step.at) < ReannounceInterval)
	return step
}

type policyPlan struct {
	clocks  policy.Clocks
	loop    reannounceStep
	blocked *time.Time
	result  policy.Result
}

func (work *PolicyAttempt) plan(row *ent.Download, sel policy.Selection, subject PolicySubject, obs *dlclient.Observation,
	now time.Time, state policy.Health, reasonClass func(string) string, simulate bool) policyPlan {
	plan := policyPlan{clocks: clocksOf(row), loop: reannounceStep{attempts: row.ReannounceAttempts, at: row.ReannouncedAt},
		blocked: row.BlockedSince}
	downloading := row.Phase == download.PhaseDownloading
	if obs != nil && downloading {
		elapsed := state.ObservationElapsed(now, row.ObservedAt, work.pollDelay)
		if row.Detail == "client_observation_unavailable" {
			elapsed = 0
		}
		plan.clocks = policy.Advance(plan.clocks, policy.Step{Obs: *obs, Caps: subject.Caps, Elapsed: elapsed, Poll: work.pollDelay, Health: state}, sel)
		plan.loop = advanceReannounce(row, subject, obs, now, elapsed, state)
		if plan.loop.holding {
			// The unregistered clock starts only after the loop (DLD-102).
			plan.clocks.Unregistered = 0
		}
	}
	switch {
	case row.Phase != download.PhaseImportBlocked:
		plan.blocked = nil
	case plan.blocked == nil:
		plan.blocked = &now
	}
	timing := policy.Timing{Now: now, Health: state, Downloading: downloading, BlockedSince: plan.blocked,
		ReasonClass: reasonClass(row.Detail), ExtractReason: strings.HasPrefix(row.Detail, "extract")}
	if row.CreatedAt != nil {
		timing.GrabbedAt = *row.CreatedAt
	}
	plan.result = policy.Evaluate(sel, plan.clocks, timing, episodesOf(row), row.StoppedByPolicy, simulate)
	return plan
}

func destructivePolicy(result policy.Result) bool {
	return slices.ContainsFunc(result.Decisions, func(decision policy.Decision) bool {
		return !decision.Simulated && (decision.Action == policy.Fail || decision.Action == policy.Stop)
	})
}

func policyNetworkDemand(row *ent.Download, sel policy.Selection, obs *dlclient.Observation, plan policyPlan) health.ProbeDemand {
	if destructivePolicy(plan.result) {
		return health.NetworkAction
	}
	if plan.loop.fire || plan.loop.holding {
		return health.NetworkClock
	}
	before := clocksOf(row)
	for condition := range sel {
		if condition == policy.NoProgress && obs != nil && row.TorrentObservation != nil &&
			obs.Downloaded > row.TorrentObservation.Downloaded {
			continue
		}
		if plan.clocks.Value(condition) > before.Value(condition) {
			return health.NetworkClock
		}
	}
	return health.NetworkCached
}

var errPolicyNeedsFreshHealth = errors.New("download policy needs fresh network health")

// policyAction is one decision and what became of it.
type policyAction struct {
	decision    policy.Decision
	unsupported bool
	// client is the client job that applies a stop or relabel (DLD-119).
	client *ClientActionArgs
}

// applyDownloadPolicy runs the policy engine for one observation. obs is
// nil for clients without byte progress (NZBFast); then only wall-clock
// conditions (max_age, import_blocked) can fire. It returns the updated row
// and a real fail decision, if any.
func (work *PolicyAttempt) Apply(ctx context.Context, row *ent.Download, subject PolicySubject, obs *dlclient.Observation) (*ent.Download, *PolicyFailure, error) {
	now := work.clock().UTC()
	policies, simulate, err := LoadPolicies(ctx, work.store.Catalog)
	if err != nil {
		return nil, nil, err
	}
	reasonClass, err := work.loadReasons(ctx, work.store.Catalog)
	if err != nil {
		return nil, nil, err
	}
	d, completion := PolicyDownload(row, subject, obs)
	selected := policy.Select(policies, d, subject.Caps, completion)
	demand := policyNetworkDemand(row, selected, obs, work.plan(row, selected, subject, obs, now, policy.Health{}, reasonClass, simulate))
	healthState, network := work.snapshots.policyHealth(ctx, now, row, subject, work.network, demand)
	var updated *ent.Download
	var failure *PolicyFailure
	apply := func(tx *store.Tx) error {
		if err := work.store.CheckFence(ctx, tx, work.fence, work.attempt); err != nil {
			return err
		}
		// Final client-action failures change policy state without moving the
		// lifecycle version. Read the current state under the same transaction
		// lock as those writers, while rejecting stale lifecycle observations.
		row, err := tx.Catalog.Download.Query().Where(download.IDEQ(row.ID), download.VersionEQ(row.Version)).Only(ctx)
		if err != nil {
			return err
		}
		d, completion := PolicyDownload(row, subject, obs)
		sel := policy.Select(policies, d, subject.Caps, completion)
		if subject.ClientID == PolicyClientNZBFast && network.Degraded() {
			if err := RememberNetworkOutage(ctx, tx, row.ID, network.Reason); err != nil {
				return err
			}
		}
		if subject.Caps.Protocol == dlclient.Torrent && obs != nil && obs.State == dlclient.StateFailed && healthState.Degraded() {
			pack, err := tx.Catalog.Download.Query().Where(download.IDEQ(row.ID), download.HasTvPack()).Exist(ctx)
			if err != nil {
				return err
			}
			if pack {
				reason := network.Reason
				if reason == "" {
					reason = "client_observation_unavailable"
				}
				if err := RememberNetworkOutage(ctx, tx, row.ID, reason); err != nil {
					return err
				}
			}
		}

		plan := work.plan(row, sel, subject, obs, now, healthState, reasonClass, simulate)
		clocks, loop, blocked, result := plan.clocks, plan.loop, plan.blocked, plan.result
		// Client-action completion can change policy episodes between the
		// preview and this fenced read. Refresh outside the transaction.
		if demand != health.NetworkAction && destructivePolicy(result) {
			return errPolicyNeedsFreshHealth
		}
		episodes := episodeList(result.Episodes)
		if obs == nil && len(result.Decisions) == 0 && slices.Equal(episodes, row.PolicyEpisodes) &&
			((blocked == nil) == (row.BlockedSince == nil)) {
			// Nothing to record: NZBFast polls stay read-only.
			updated = row
			return nil
		}
		stopped := row.StoppedByPolicy
		actions := make([]policyAction, 0, len(result.Decisions))
		for _, decision := range result.Decisions {
			action := policyAction{decision: decision}
			if !decision.Simulated {
				job := ClientActionArgs{Client: subject.PollID, Download: row.ID, Ref: row.ClientID,
					Condition: string(decision.Condition), PolicyID: decision.Policy.ID, Policy: decision.Policy.Name}
				switch decision.Action {
				case policy.Stop:
					if subject.stopper == nil || row.ClientID == "" {
						action.unsupported = true
					} else {
						job.Action = ClientStop
						action.client, stopped = &job, true
					}
				case policy.Relabel:
					if subject.labeler == nil || row.ClientID == "" {
						action.unsupported = true
					} else {
						job.Action, job.Label = ClientRelabel, decision.Policy.ActionParams.Label
						action.client = &job
					}
				}
			}
			actions = append(actions, action)
		}
		if decision, ok := result.Fail(); ok {
			failure = &PolicyFailure{condition: decision.Condition, options: policy.FailOptions(decision.Policy, d)}
		}
		speed, err := json.Marshal(clocks.Speed)
		if err != nil {
			return err
		}
		update := tx.Catalog.Download.UpdateOneID(row.ID).Where(download.VersionEQ(row.Version)).
			SetNoProgressSeconds(clocks.NoProgress).SetProgressMarkBytes(clocks.ProgressMark).SetMetadataSeconds(clocks.Metadata).
			SetSlowSeconds(clocks.Slow).SetSlowEtaSeconds(clocks.SlowETA).SetUnregisteredSeconds(clocks.Unregistered).
			SetNoSeedersSeconds(clocks.NoSeeders).SetSpeedWindow(speed).SetPolicyEpisodes(episodes).SetStoppedByPolicy(stopped).
			SetNillableBlockedSince(blocked).SetReannounceAttempts(loop.attempts).SetNillableReannouncedAt(loop.at)
		if blocked == nil {
			update.ClearBlockedSince()
		}
		if obs != nil {
			update.SetObservedAt(now).SetTorrentObservation(ObservationOf(*obs))
			if private := MergePrivate(row.Private, obs.Private); private != nil {
				update.SetPrivate(*private)
			}
			if row.Retention == download.RetentionNone {
				update.SetRetention(download.RetentionActive)
			}
		}
		if updated, err = update.Save(ctx); err != nil {
			return err
		}
		for _, action := range actions {
			if err := work.recordPolicyAction(ctx, tx, updated, subject, action, failure); err != nil {
				return err
			}
			if action.client != nil {
				if err := work.jobs.EnqueueClientAction(ctx, tx, *action.client); err != nil {
					return err
				}
			}
		}
		if loop.fire {
			return work.jobs.EnqueueClientAction(ctx, tx, ClientActionArgs{Client: subject.PollID, Download: row.ID,
				Action: ClientReannounce, Ref: row.ClientID})
		}
		return nil
	}
	err = work.store.Transact(ctx, apply)
	if errors.Is(err, errPolicyNeedsFreshHealth) {
		demand = health.NetworkAction
		healthState, network = work.snapshots.policyHealth(ctx, now, row, subject, work.network, demand)
		err = work.store.Transact(ctx, apply)
	}
	if err != nil {
		return nil, nil, err
	}
	if obs != nil {
		work.publishProgress(ctx, row.ID, *obs, now)
	}
	return updated, failure, nil
}

// recordPolicyAction writes the DownloadEvent of one decision and, for a
// real notify, publishes download.attention once per episode (DLD-057).
func (work *PolicyAttempt) recordPolicyAction(ctx context.Context, tx *store.Tx, row *ent.Download, subject PolicySubject, action policyAction, failure *PolicyFailure) error {
	decision := action.decision
	eventType := decision.EventType()
	switch {
	case action.unsupported:
		eventType = "policy_skipped"
	}
	data := map[string]any{"policyId": decision.Policy.ID, "action": decision.Action, "seconds": decision.Elapsed,
		"afterSeconds": decision.Policy.AfterSeconds, "simulated": decision.Simulated}
	if decision.Action == policy.Fail {
		params := decision.Policy.ActionParams
		if failure != nil && !decision.Simulated {
			params = failure.options
		}
		data["blocklist"], data["search"], data["clientDisposition"] = params.Blocklist, params.Search, params.ClientDisposition
	}
	if decision.Action == policy.Relabel {
		data["label"] = decision.Policy.ActionParams.Label
	}
	if action.unsupported {
		data["unsupported"] = true
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if err := tx.Catalog.DownloadEvent.Create().SetDownloadID(row.ID).SetType(eventType).SetReason(string(decision.Condition)).
		SetDetail(decision.Policy.Name).SetData(raw).Exec(ctx); err != nil {
		return err
	}
	slog.InfoContext(ctx, "Download policy fired", "download", row.ID, "condition", decision.Condition, "action", decision.Action,
		"simulated", decision.Simulated, "policy", decision.Policy.ID)
	metricAction := string(decision.Action)
	if decision.Simulated {
		metricAction = "would_" + metricAction
	}
	series.DownloadPolicyFired(string(decision.Condition), metricAction)
	// An import_blocked notify at 0 s coincides with entering the blocked
	// phase, which already publishes download.manual_interaction_required
	// once per episode (DLD-088); a second notification would repeat it.
	// A delayed import_blocked policy is a reminder and still notifies.
	duplicate := decision.Condition == policy.ImportBlocked && decision.Policy.AfterSeconds == 0
	if decision.Action == policy.Notify && !decision.Simulated && !duplicate {
		return notifyAttention(ctx, tx, row, subject.MediaKind, work.requester, decision.Condition)
	}
	return nil
}

// publishProgress shares observation state ephemerally (PLT-071).
func (work *PolicyAttempt) publishProgress(ctx context.Context, id string, obs dlclient.Observation, at time.Time) {
	observation := ObservationOf(obs)
	if err := work.store.PublishEphemeral(ctx, "activity", store.DownloadProgressKind, map[string]any{
		"type": store.DownloadProgressKind, "resource": "download", "id": id, "observedAt": at,
		"state": observation.State, "progress": observation.Progress, "ratio": observation.Ratio,
		"seeds": observation.Seeds, "peers": observation.Peers, "downRate": observation.DownRate,
		"etaSeconds": observation.ETASeconds,
	}); err != nil {
		slog.DebugContext(ctx, "Could not publish download progress", "download", id, "error", err)
	}
}

// downloadTargets returns a Download's (item, slot) pairs.
func Targets(ctx context.Context, tx *store.Tx, id string) ([]*ent.DownloadTarget, error) {
	return tx.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(id)).Order(ent.Asc(downloadtarget.FieldID)).All(ctx)
}

// notifyAttention publishes download.attention{condition} (DLD-057,
// DLD-122) with the Download's targets.
func notifyAttention(ctx context.Context, tx *store.Tx, row *ent.Download, mediaKind, owner string, condition policy.Condition) error {
	targets, err := Targets(ctx, tx, row.ID)
	if err != nil || len(targets) == 0 {
		return err
	}
	pairs := make([]map[string]string, 0, len(targets))
	for _, target := range targets {
		pairs = append(pairs, map[string]string{"itemId": strconv.FormatInt(target.ItemID, 10), "slot": target.SlotDefinitionID})
	}
	kind := "movie"
	if mediaKind == "tv" {
		kind = access.KindTV
	}
	payload, err := json.Marshal(map[string]any{"downloadId": row.ID, "releaseTitle": row.ReleaseTitle, "targets": pairs,
		"reason": string(condition), "condition": string(condition)})
	if err != nil {
		return err
	}
	actor := contract.Actor{Type: "system", ID: "download"}
	if owner != "" {
		actor = contract.Actor{Type: "user", ID: owner}
	}
	return tx.Publish(ctx, "notifications", contract.Attention, contract.Source{
		Actor: actor, Subject: contract.Subject{Kind: kind, ID: pairs[0]["itemId"], Slot: pairs[0]["slot"]},
		OwnerID: owner, Severity: "warning", Data: payload,
	})
}

// contentBlocked is the failure reason of the grab-time content checkpoint
// (DLD-015, DLD-063).
const ContentBlocked = "grab_content_blocked"

// policyFailureReason reports a failure the policy engine decided: a
// condition, or the content checkpoint.
func PolicyFailureReason(reason string) bool {
	return reason == ContentBlocked || reason == nzbfast.DetailEncrypted || slices.Contains(policy.Conditions, policy.Condition(reason))
}

// policyFailOptions returns the options of the policy fail decision that
// moved a Download to failed with reason, if one did. A content-blocked
// grab blocklists the release and searches again.
func PolicyFailOptions(ctx context.Context, tx *store.Tx, id, reason string) (policy.ActionParams, bool, error) {
	if reason == ContentBlocked || reason == nzbfast.DetailEncrypted {
		return policy.ActionParams{Blocklist: true, Search: true}, true, nil
	}
	if !slices.Contains(policy.Conditions, policy.Condition(reason)) {
		return policy.ActionParams{}, false, nil
	}
	event, err := tx.Catalog.DownloadEvent.Query().Where(downloadevent.DownloadIDEQ(id), downloadevent.TypeEQ("policy_fail"),
		downloadevent.ReasonEQ(reason)).Order(ent.Desc(downloadevent.FieldID)).First(ctx)
	if ent.IsNotFound(err) {
		return policy.ActionParams{}, false, nil
	}
	if err != nil {
		return policy.ActionParams{}, false, err
	}
	var data struct {
		Blocklist         bool               `json:"blocklist"`
		Search            bool               `json:"search"`
		ClientDisposition policy.Disposition `json:"clientDisposition"`
	}
	if err := json.Unmarshal(event.Data, &data); err != nil {
		return policy.ActionParams{}, false, err
	}
	return policy.ActionParams{Blocklist: data.Blocklist, Search: data.Search, ClientDisposition: data.ClientDisposition}, true, nil
}

// removalFor maps a client disposition to the pending removal the seeding
// manager applies. keep and stop leave the payload with the manager.
func RemovalFor(disposition policy.Disposition) *download.Removal {
	switch disposition {
	case policy.DispositionRemove:
		removal := download.RemovalRemove
		return &removal
	case policy.DispositionRemoveData:
		removal := download.RemovalRemoveData
		return &removal
	default:
		return nil
	}
}

func RunningPolicyClocks(row *ent.Download, policies []policy.Policy, reasonClass func(string) string, simulate bool, subject PolicySubject) []map[string]any {
	d, completion := PolicyDownload(row, subject, nil)
	if row.TorrentObservation != nil {
		completion = row.TorrentObservation.Progress * 100
	}
	sel := policy.Select(policies, d, subject.Caps, completion)
	timing := policy.Timing{Now: time.Now().UTC(), Downloading: row.Phase == download.PhaseDownloading, BlockedSince: row.BlockedSince,
		ReasonClass: reasonClass(row.Detail), ExtractReason: strings.HasPrefix(row.Detail, "extract")}
	if row.CreatedAt != nil {
		timing.GrabbedAt = *row.CreatedAt
	}
	running := policy.RunningClocks(sel, clocksOf(row), timing, simulate)
	out := make([]map[string]any, 0, len(running))
	for _, clock := range running {
		out = append(out, map[string]any{"condition": clock.Condition, "seconds": clock.Seconds,
			"afterSeconds": clock.AfterSeconds, "action": clock.Action, "simulate": clock.Simulate})
	}
	return out
}

// contentCheck runs the grab-time file-content checkpoint (DLD-063) and,
// for clients without file selection, whose file list is known at add,
// the post-metadata one (DLD-064). It records each file with its class and
// verdict and returns the failure reason, or "". Rules that no longer
// compile fail open: the importer's class checks still apply (DLD-065).
func (work *PolicyAttempt) ContentCheck(ctx context.Context, row *ent.Download, mediaKind string, files []dlclient.File, caps dlclient.Caps) (string, error) {
	if len(files) == 0 {
		return "", nil
	}
	content, err := LoadContentPolicy(ctx, work.store.Catalog, mediaKind)
	if err != nil {
		return "", err
	}
	check, err := content.Check(files, caps.Unpacks)
	if err != nil {
		slog.WarnContext(ctx, "File-content rules do not compile; the grab is not checked", "kind", mediaKind, "error", err)
		return "", nil
	}
	outcome := policy.Checkpoint1(check)
	if outcome.Fail == "" {
		if second := policy.Checkpoint2(content, check, caps.FileSelection); second.Fail != "" {
			outcome.Fail = ContentBlocked
		}
	}
	err = work.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.store.CheckFence(ctx, tx, work.fence, work.attempt); err != nil {
			return err
		}
		if _, err := tx.Catalog.DownloadFile.Delete().Where(downloadfile.DownloadIDEQ(row.ID)).Exec(ctx); err != nil {
			return err
		}
		blocked, skipped := 0, 0
		for _, file := range check.Files {
			if file.Verdict == policy.Deny {
				blocked++
			} else if file.Verdict == policy.Skip {
				skipped++
			}
			verdict := downloadfile.Verdict(file.Verdict)
			if outcome.Fail == "" && file.Verdict == policy.Deny {
				// The download proceeds; a denied file is skipped (DLD-063).
				verdict = downloadfile.VerdictSkip
			}
			if err := tx.Catalog.DownloadFile.Create().SetDownloadID(row.ID).SetIdx(file.Index).SetPath(file.Path).
				SetSize(max(file.Size, 0)).SetVerdict(verdict).SetClass(downloadfile.Class(file.Class)).Exec(ctx); err != nil {
				return err
			}
		}
		eventType := "content_checked"
		if outcome.Fail != "" {
			eventType = "content_blocked"
		}
		data, err := json.Marshal(map[string]any{"files": len(check.Files), "blocked": blocked, "skipped": skipped,
			"onBlocked": content.OnBlocked, "mode": content.Mode})
		if err != nil {
			return err
		}
		return tx.Catalog.DownloadEvent.Create().SetDownloadID(row.ID).SetType(eventType).SetReason(mediaKind).SetData(data).Exec(ctx)
	})
	if err == nil && outcome.Fail != "" {
		series.DownloadPolicyFired("content_blocked", string(policy.Fail))
	}
	return outcome.Fail, err
}

// torrentFiles lists a fetched .torrent's files; a magnet has none yet.
func TorrentFiles(data []byte) []dlclient.File {
	files, err := metainfo.Files(data)
	if err != nil {
		return nil
	}
	out := make([]dlclient.File, 0, len(files))
	for _, file := range files {
		out = append(out, dlclient.File{Index: file.Index, Path: file.Path, Size: file.Length})
	}
	return out
}

// nzbFiles lists the files an NZB names.
func NZBFiles(document []byte) []dlclient.File {
	files, _ := policy.NZBFiles(document)
	return files
}
