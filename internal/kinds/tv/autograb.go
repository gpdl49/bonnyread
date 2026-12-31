package tv

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/seeding"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Automatic grabbing for TV (04-evaluation §3.12–3.17, §5.1, §5.3).
//
// Autograb is the TV grab transaction of EVL-093 for one TitleSlot and
// season. It reuses the movie path's candidate pool, hold and decision
// tables and the evaluate package's stage 5c (Timing) and stage 6
// (SelectTV): every candidate is evaluated against one season snapshot read
// inside the caller's transaction, the hold windows are per (slot, Item)
// (EVL-075), selection runs over the batch together with the slot's holds
// (EVL-083–088), and the selected accepted releases are committed through
// commitTVGrab. Dispatch to download clients and pack commits are owned by
// the download threads; commitTVGrab is their seam.

// Bonnyread reason codes recorded on TV automatic grab decisions, additive
// under EVL-111.
const (
	// TVCommitUnsupported leaves selection free to pick an alternative for
	// a release outside the supported single-episode and Usenet pack paths.
	TVCommitUnsupported = "TVCommitUnsupported"
	// TVSlotBusy: another download or pack claim holds the episode.
	TVSlotBusy = "TVSlotBusy"
	// TVSlotNotAcquirable: the episode slot is no longer eligible.
	TVSlotNotAcquirable = "TVSlotNotAcquirable"
	// IndexerUnavailable: the hold's indexer was removed.
	IndexerUnavailable = "IndexerUnavailable"
	// SelectionGreedy: selection used the greedy fallback (EVL-086).
	SelectionGreedy = "SelectionGreedy"
)

type automaticTVEvaluationKey struct{}

// WithAutomaticEvaluation marks a context as the server's own TV grab
// transaction, which runs without a principal.
func WithAutomaticEvaluation(ctx context.Context) context.Context {
	return context.WithValue(ctx, automaticTVEvaluationKey{}, true)
}

func AutomaticEvaluation(ctx context.Context) bool {
	marked, _ := ctx.Value(automaticTVEvaluationKey{}).(bool)
	return marked
}

// tvJudged is one evaluated TV candidate.
type tvJudged struct {
	*Candidate
	decision evaluate.Decision
	timed    evaluate.Decision // the stage 5 decision selection starts from
	extra    []string          // grab refusals beyond the evaluation
	window   time.Time
	verdict  grabdecision.Verdict
	params   map[string]any // the selection finding of a Fallback hold
	download *ent.Download
	deferred *evaluation.GrabHold
}

func (j *tvJudged) selectable() bool {
	d := j.decision
	return d.Matched && len(j.extra) == 0 && len(d.Gain) > 0 && len(d.Episodes) > 0 &&
		(d.Verdict == evaluate.Accept || d.Verdict == evaluate.Deferred)
}

// AutograbResult reports what one TV grab transaction did.
type AutograbResult struct {
	Grabbed []*ent.Download
	Held    []string // release keys deferred for a later resolve
	DueAt   time.Time
}

// AutograbEpisode runs the TV grab transaction for the TitleSlot and
// season of an episode ItemSlot; it is the entry point for episode searches.
func (s *Search) AutograbEpisode(ctx context.Context, tx *store.Tx, itemSlotID int64, source grabdecision.Source,
	offered []Candidate, now time.Time) (AutograbResult, error) {
	slot, err := tx.Catalog.ItemSlot.Query().Where(itemslot.IDEQ(itemSlotID)).
		WithItem(func(q *ent.ItemQuery) { q.WithEpisodeInfo() }).Only(ctx)
	if ent.IsNotFound(err) {
		return AutograbResult{}, nil
	}
	if err != nil {
		return AutograbResult{}, err
	}
	info := slot.Edges.Item.Edges.EpisodeInfo
	if info == nil {
		return AutograbResult{}, nil
	}
	return s.Autograb(ctx, tx, slot.TitleSlotID, info.SeasonID, source, offered, now)
}

// Autograb evaluates the offered releases together with the holds of one
// TitleSlot and season, selects the best combination, grabs the selected
// accepted releases, persists holds and decisions, and schedules the
// resolve job at the next due time.
func (s *Search) Autograb(ctx context.Context, tx *store.Tx, titleSlotID, seasonID int64, source grabdecision.Source,
	offered []Candidate, now time.Time) (AutograbResult, error) {
	var result AutograbResult
	now = now.UTC()
	ctx = WithAutomaticEvaluation(ctx)
	ofSeason := []predicate.PendingGrab{pendinggrab.TitleSlotIDEQ(titleSlotID), pendinggrab.SeasonIDEQ(seasonID)}
	// Lock before taking the evaluation snapshot so the incumbents are
	// current when a scheduled search, feed or manual grab races this work.
	slotIDs, err := tx.Catalog.ItemSlot.Query().Where(itemslot.TitleSlotIDEQ(titleSlotID),
		itemslot.HasItemWith(item.KindEQ(item.KindEpisode), item.ContainerIDEQ(seasonID))).
		Order(itemslot.ByID()).IDs(ctx)
	if err != nil {
		return result, err
	}
	if err := downloadrow.LockItemSlots(ctx, tx.Catalog, slotIDs...); err != nil {
		return result, err
	}
	snapshot, err := s.ReadSeasonEvaluation(ctx, tx.Catalog, titleSlotID, seasonID, now, "")
	var refusal *Problem
	if errors.As(err, &refusal) {
		// Stale holds cannot be used after a monitoring or numbering change.
		_, err := tx.Catalog.PendingGrab.Delete().Where(ofSeason...).Exec(ctx)
		return result, err
	}
	if err != nil {
		return result, err
	}
	version, err := tvSlotVersion(ctx, tx.Catalog, slotIDs)
	if err != nil {
		return result, err
	}
	if _, err := tx.Catalog.PendingGrab.Delete().Where(append(ofSeason, pendinggrab.ExpiresAtLTE(now))...).Exec(ctx); err != nil {
		return result, err
	}
	holds, err := tx.Catalog.PendingGrab.Query().Where(ofSeason...).Order(ent.Asc(pendinggrab.FieldID)).All(ctx)
	if err != nil {
		return result, err
	}
	pool := mergeCandidates(holds, offered)
	if len(pool) == 0 {
		return result, nil
	}
	policy := snapshot.Target.Delay
	if root, err := tx.Catalog.RootFolder.Get(ctx, snapshot.rootID); err == nil {
		if issue, free := s.inspectRoot(root); issue == "" {
			snapshot.Target.FreeSpace = []evaluate.Space{{Location: "library", Available: free}}
		}
	} else if !ent.IsNotFound(err) {
		return result, err
	}
	indexers, err := tvIndexers(ctx, tx.Catalog, pool)
	if err != nil {
		return result, err
	}

	// Stages 0–5b for every candidate.
	base := snapshot.options
	judgedAll := make([]*tvJudged, 0, len(pool))
	for _, c := range pool {
		j := &tvJudged{Candidate: c}
		row := indexers[c.IndexerID]
		if row == nil {
			j.decision = evaluate.Decision{ReleaseID: c.Key, Matched: c.hold != nil}
			j.extra = append(j.extra, IndexerUnavailable)
		} else {
			snapshot.options = tvOptions(base, c.source, now)
			j.decision = snapshot.Evaluate(ctx, row, c.Release)
		}
		judgedAll = append(judgedAll, j)
	}
	snapshot.options = base

	// The hold window of each ItemSlot over its acceptable candidates
	// (EVL-075); a candidate is releasable when any of its Items is, so its
	// window is the earliest of its Items' windows. Then stage 5c.
	itemWindows := map[int]time.Time{}
	for _, j := range judgedAll {
		if !j.selectable() {
			continue
		}
		start := evaluate.WindowStart(j.Release.PublishedAt, j.firstSeen)
		for _, episode := range j.decision.Gain {
			if prior, ok := itemWindows[episode]; !ok || start.Before(prior) {
				itemWindows[episode] = start
			}
		}
	}
	for _, j := range judgedAll {
		if !j.selectable() {
			continue
		}
		for _, episode := range j.decision.Gain {
			if start := itemWindows[episode]; j.window.IsZero() || start.Before(j.window) {
				j.window = start
			}
		}
		opt := tvOptions(base, j.source, now)
		target, err := snapshot.releaseTarget(j.Release.Title)
		if err != nil {
			return result, err
		}
		j.decision = snapshot.compiled.Timing(j.decision, evaluation.EvaluateRelease(j.Key, j.IndexerID, j.Release),
			target, policy, j.window, opt)
	}
	for _, j := range judgedAll {
		j.timed = j.decision
	}

	// Stage 6 and commit. A selected release the commit refuses drops out
	// and selection runs again over the rest; committed releases stay
	// committed and their Items are no longer available to the others.
	committed := map[int]string{} // episode number to the release that covers it
	var committedIDs []string
	for {
		var batch, held []evaluate.Decision
		byID := map[string]*tvJudged{}
		for _, j := range judgedAll {
			if !j.selectable() || j.download != nil || overlaps(j.decision.Episodes, committed) {
				continue
			}
			byID[j.Key] = j
			j.decision, j.verdict, j.params = j.timed, "", nil
			if j.hold != nil && !slices.ContainsFunc(offered, func(o Candidate) bool { return o.Key == j.Key }) {
				held = append(held, j.timed)
			} else {
				batch = append(batch, j.timed)
			}
		}
		selections := evaluate.SelectTV(batch, held, 0)
		refused := false
		for _, selection := range selections {
			j := byID[selection.Decision.ReleaseID]
			if j == nil {
				continue
			}
			switch {
			case selection.Selected && selection.Decision.Verdict == evaluate.Accept:
				row, code, err := s.commitTVGrab(ctx, tx, snapshot, indexers[j.IndexerID], j, now)
				var hold *evaluation.GrabHold
				if errors.As(err, &hold) {
					hold.LimitLifetime(j.firstSeen)
					if !hold.ExpiresAt.After(now) {
						j.extra = append(j.extra, "HoldExpired")
						refused = true
						continue
					}
					j.deferred = hold
					j.timed = hold.Defer(j.timed)
					refused = true
					continue
				}
				if err != nil {
					return result, err
				}
				if code != "" {
					j.extra = append(j.extra, code)
					if code == "IncumbentChanged" {
						if source != grabdecision.SourceResolve {
							if err := s.ScheduleResolve(ctx, tx, titleSlotID, seasonID, now); err != nil {
								return result, err
							}
						}
					} else {
						refused = true
					}
					continue
				}
				j.download, j.verdict, j.params = row, grabdecision.VerdictGrabbed, nil
				result.Grabbed = append(result.Grabbed, row)
				committedIDs = append(committedIDs, j.Key)
				for _, episode := range j.decision.Episodes {
					committed[episode] = j.Key
				}
			case selection.Decision.Verdict == evaluate.Deferred:
				j.verdict, j.params = grabdecision.VerdictHeld, nil
			case selection.Fallback:
				j.verdict, j.params = grabdecision.VerdictFallback, selectionParams(selection.Decision)
			}
			j.decision.Findings, j.decision.SelectionFallback = selection.Decision.Findings, selection.Decision.SelectionFallback
		}
		if !refused {
			break
		}
	}

	for _, j := range judgedAll {
		if !j.decision.Matched {
			// Unmatched releases keep no hold and no decision (EVL-099).
			if err := evaluation.DeleteHold(ctx, tx, j.hold); err != nil {
				return result, err
			}
			continue
		}
		verdict := j.verdict
		switch {
		case j.download != nil:
		case !j.selectable():
			verdict = grabdecision.VerdictRejected
		case overlaps(j.decision.Episodes, committed):
			if j.decision.Verdict == evaluate.Deferred {
				verdict = grabdecision.VerdictHeld
			} else {
				verdict = grabdecision.VerdictFallback
				j.params = map[string]any{"code": string(evaluate.SupersededBy), "release_ids": slices.Clone(committedIDs)}
			}
		case verdict == "":
			verdict = grabdecision.VerdictRejected
		}
		var err error
		switch verdict {
		case grabdecision.VerdictHeld:
			result.Held = append(result.Held, j.Key)
			if result.DueAt.IsZero() || j.decision.Until.Before(result.DueAt) {
				result.DueAt = j.decision.Until
			}
			reason, params := pendinggrab.ReasonDelay, evaluation.DelayParams(j.decision)
			var expires *time.Time
			if j.deferred != nil {
				reason, params, expires = j.deferred.Reason, j.deferred.Params(), &j.deferred.ExpiresAt
			}
			err = saveTVHold(ctx, tx, snapshot, j, reason, params, j.decision.Until, expires)
		case grabdecision.VerdictFallback:
			expires := now.Add(evaluation.FallbackTTL)
			if j.hold != nil && j.hold.Reason == pendinggrab.ReasonFallback && j.hold.ExpiresAt != nil {
				expires = *j.hold.ExpiresAt
			}
			err = saveTVHold(ctx, tx, snapshot, j, pendinggrab.ReasonFallback, j.params, expires, &expires)
		default:
			err = evaluation.DeleteHold(ctx, tx, j.hold)
		}
		if err != nil {
			return result, err
		}
		if err := recordTVDecision(ctx, tx, snapshot, version, source, j, verdict); err != nil {
			return result, err
		}
	}
	if len(result.Held) > 0 {
		if err := s.ScheduleResolve(ctx, tx, titleSlotID, seasonID, result.DueAt); err != nil {
			return result, err
		}
	}
	return result, nil
}

// tvOptions sets the per-candidate mode of an automatic TV evaluation.
func tvOptions(base evaluate.Options, source pendinggrab.Source, now time.Time) evaluate.Options {
	base.Mode, base.Explain, base.Now = evaluate.Mode(source), true, now
	return base
}

// mergeCandidates merges holds with offered releases: an offered release
// refreshes its hold's snapshot and keeps its first-seen time.
func mergeCandidates(holds []*ent.PendingGrab, offered []Candidate) []*Candidate {
	var pool []*Candidate
	byKey := map[string]*Candidate{}
	for _, h := range holds {
		c := NewCandidate(h.ReleaseKey, h.IndexerID, h.Release, h.Source, h.FirstSeenAt)
		c.hold = h
		byKey[c.Key] = &c
		pool = append(pool, &c)
	}
	for _, o := range offered {
		if prior, ok := byKey[o.Key]; ok {
			prior.Release, prior.source = o.Release, o.source
			continue
		}
		c := o
		byKey[c.Key] = &c
		pool = append(pool, &c)
	}
	return pool
}

func tvIndexers(ctx context.Context, client *ent.Client, pool []*Candidate) (map[string]*ent.Indexer, error) {
	ids := make([]string, 0, len(pool))
	for _, c := range pool {
		ids = append(ids, c.IndexerID)
	}
	rows, err := client.Indexer.Query().Where(indexer.IDIn(ids...)).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*ent.Indexer, len(rows))
	for _, row := range rows {
		out[row.ID] = row
	}
	return out, nil
}

func tvSlotVersion(ctx context.Context, client *ent.Client, slotIDs []int64) (int64, error) {
	versions, err := client.ItemSlot.Query().Where(itemslot.IDIn(slotIDs...)).Select(itemslot.FieldVersion).Ints(ctx)
	if err != nil {
		return 0, err
	}
	var version int64 = 1
	for _, v := range versions {
		version = max(version, int64(v))
	}
	return version, nil
}

func overlaps(episodes []int, committed map[int]string) bool {
	return slices.ContainsFunc(episodes, func(episode int) bool { _, ok := committed[episode]; return ok })
}

// selectionParams is the stage 6 finding a Fallback hold carries
// (EVL-084, EVL-088): DominatedBy, else SupersededBy, with HeldBy noted.
func selectionParams(d evaluate.Decision) map[string]any {
	var params map[string]any
	for _, f := range d.Findings {
		if f.Stage != evaluate.StageSelection {
			continue
		}
		if params == nil || f.Code == evaluate.DominatedBy {
			params = map[string]any{"code": string(f.Code)}
			for k, v := range f.Params {
				params[k] = v
			}
		}
		if f.Code == evaluate.HeldBy {
			params["held_by"] = f.Params["release_ids"]
		}
	}
	return params
}

// commitTVGrab commits one selected TV release (EVL-093). It returns a
// refusal code instead of an error when the release cannot be grabbed, so
// selection can pick the next best combination. Single episodes go through
// the interactive claims: Usenet to NZBFast, torrents to the selected
// torrent client (DLD-023) with the seed obligation captured at grab. Season
// packs and multi-episode releases become pack Downloads (commitTVPackGrab).
func (s *Search) commitTVGrab(ctx context.Context, tx *store.Tx, snapshot *SeasonEvaluation, row *ent.Indexer, j *tvJudged, now time.Time) (*ent.Download, string, error) {
	d := j.decision
	if row == nil {
		return nil, IndexerUnavailable, nil
	}
	torrent := j.Release.Protocol == model.ProtocolTorrent
	admit := func() error {
		if !torrent && s.usenetTarget() == "" {
			return evaluation.ClientHold(now, "ClientUnavailable", j.hold)
		}
		if torrent && qbittorrent.Magnet(j.Release.Download) {
			return nil
		}
		reset, err := s.managed.GrabBudgetReset(ctx, tx, row)
		if err == nil && !reset.IsZero() {
			return evaluation.BudgetHold(reset)
		}
		return err
	}
	if d.FullSeason || len(d.Episodes) > 1 {
		if !PackIndexerEnabled(ctx, row) {
			return nil, TVCommitUnsupported, nil
		}
		if err := admit(); err != nil {
			return nil, "", err
		}
		pack, code, err := s.commitTVPackGrab(ctx, tx, snapshot, row, j)
		if errors.Is(err, s.refusals.TorrentNotConfigured) {
			return nil, "", evaluation.ClientHold(now, acquisition.TorrentClientUnavailable, j.hold)
		}
		return pack, code, err
	}
	if len(d.Episodes) != 1 || (j.Release.Protocol != "" && j.Release.Protocol != model.ProtocolUsenet && !torrent) {
		return nil, TVCommitUnsupported, nil
	}
	slotID := snapshot.SlotByNumber[d.Episodes[0]]
	if slotID == 0 {
		return nil, TVSlotNotAcquirable, nil
	}
	check := SafeNZBURL
	if torrent {
		check = SafeTorrentURL
	}
	link, err := check(row, j.Release.Download)
	if err != nil {
		return nil, evaluation.UntrustedNZBOrigin, nil
	}
	release := model.Release{ID: j.Key, Title: j.Release.Title, Protocol: model.ProtocolUsenet, NZBURL: link,
		SizeBytes: j.Release.Size, Matched: true, Accepted: true, Reasons: d.Reasons(), Metadata: evaluation.ReleaseMetadata(managed.WithEvaluationIndexer(j.Release, row), d)}
	if torrent {
		release.Protocol = model.ProtocolTorrent
		release.Seed = seeding.PolicyFromAttributes(j.Release.Attributes)
	}
	download, _, created, err := s.reserveEpisodeGrab(ctx, tx, slotID, release, "", admit)
	if errors.Is(err, s.refusals.TorrentNotConfigured) {
		return nil, "", evaluation.ClientHold(now, acquisition.TorrentClientUnavailable, j.hold)
	}
	if code, err := ClaimRefusal(err, created); code != "" || err != nil {
		return nil, code, err
	}
	return download, "", nil
}

// tvTargetAttached publishes and announces a slot attached to an existing
// Download (EVL-091, TargetAttached). The Download is already submitted, so
// no submit job follows.
func (s *Search) tvTargetAttached(ctx context.Context, tx *store.Tx, row *ent.Download, slotID int64, requester string) error {
	if err := PublishDownload(ctx, tx, row, "target_attached"); err != nil {
		return err
	}
	slot, err := tx.Catalog.ItemSlot.Get(ctx, slotID)
	if err != nil {
		return err
	}
	return NotifyDownload(ctx, tx, contract.Grabbed, row, slot, requester, nil)
}

// ClaimRefusal maps a TV grab claim's outcome to a refusal code; an
// unexpected error is returned as is.
func ClaimRefusal(err error, created bool) (string, error) {
	switch {
	case errors.Is(err, downloads.ErrIncumbentChanged):
		return "IncumbentChanged", nil
	case errors.Is(err, downloads.ErrPackPartialReplacement):
		return "RunningPackPartialReplacement", nil
	case errors.Is(err, store.ErrTVSlotBusy):
		return TVSlotBusy, nil
	case errors.Is(err, store.ErrTVReleaseUsed), errors.Is(err, store.ErrTVDownloadRestored):
		return evaluation.DownloadExists, nil
	case errors.Is(err, store.ErrTVReleaseInvalid):
		return evaluation.UntrustedNZBOrigin, nil
	case errors.Is(err, store.ErrTVSlotNotEligible), errors.Is(err, model.ErrTVMonitoringRootUnavailable),
		errors.Is(err, model.ErrTVMonitoringSlotUnavailable), errors.Is(err, model.ErrTVMonitoringProfileUnavailable),
		errors.Is(err, model.ErrTVMonitoringPathInvalid), errors.Is(err, store.ErrTVRootKindMismatch), errors.Is(err, store.ErrTVRootSlotMismatch):
		return TVSlotNotAcquirable, nil
	case err != nil:
		return "", err
	case !created:
		return evaluation.DownloadExists, nil
	}
	return "", nil
}

func (snapshot *SeasonEvaluation) payloadSlots(episodes []int) []int64 {
	out := make([]int64, 0, len(episodes))
	for _, episode := range episodes {
		if id := snapshot.SlotByNumber[episode]; id != 0 {
			out = append(out, id)
		}
	}
	return out
}

// anchorItem is the Item a TV hold or decision row is keyed by: the first
// episode of the release's payload with a catalog Item.
func (snapshot *SeasonEvaluation) anchorItem(d evaluate.Decision) int64 {
	for _, episode := range d.Episodes {
		if id := snapshot.itemByNumber[episode]; id != 0 {
			return id
		}
	}
	for _, id := range snapshot.itemByNumber {
		return id
	}
	return 0
}

func saveTVHold(ctx context.Context, tx *store.Tx, snapshot *SeasonEvaluation, j *tvJudged, reason pendinggrab.Reason,
	params map[string]any, due time.Time, expires *time.Time) error {
	slots := snapshot.payloadSlots(j.decision.Episodes)
	if j.hold != nil {
		update := tx.Catalog.PendingGrab.UpdateOneID(j.hold.ID).SetTitle(j.Release.Title).SetRelease(j.Release).
			SetSource(j.source).SetReason(reason).SetReasonParams(params).SetWindowStart(j.window).SetDueAt(due).
			SetItemSlotIds(slots)
		if expires != nil {
			update.SetExpiresAt(*expires)
		} else {
			update.ClearExpiresAt()
		}
		return update.Exec(ctx)
	}
	placement := snapshot.placement
	return tx.Catalog.PendingGrab.Create().SetItemID(snapshot.anchorItem(j.decision)).SetSlot(placement.SlotDefinitionID).
		SetTitleSlotID(placement.ID).SetSeasonID(snapshot.Offer.SeasonID).SetItemSlotIds(slots).
		SetReleaseKey(j.Key).SetIndexerID(j.IndexerID).SetTitle(j.Release.Title).SetRelease(j.Release).SetSource(j.source).
		SetReason(reason).SetReasonParams(params).SetFirstSeenAt(j.firstSeen).SetWindowStart(j.window).SetDueAt(due).
		SetNillableExpiresAt(expires).Exec(ctx)
}

func recordTVDecision(ctx context.Context, tx *store.Tx, snapshot *SeasonEvaluation, version int64, source grabdecision.Source,
	j *tvJudged, verdict grabdecision.Verdict) error {
	d := j.decision
	codes := append(d.Reasons(), j.extra...)
	findings := make([]model.EvaluationFinding, 0, len(d.Findings))
	for _, f := range d.Findings {
		findings = append(findings, model.EvaluationFinding{Stage: string(f.Stage), Code: string(f.Code), Outcome: string(f.Outcome), Params: f.Params})
	}
	if d.SelectionFallback {
		// The component exhausted the exact search budget (EVL-086).
		findings = append(findings, model.EvaluationFinding{Stage: string(evaluate.StageSelection), Code: SelectionGreedy, Outcome: string(evaluate.Pass)})
	}
	if verdict == grabdecision.VerdictFallback && j.params != nil {
		if code, _ := j.params["code"].(string); code != "" && !slices.Contains(codes, code) {
			codes = append(codes, code)
		}
	}
	protocol := j.Release.Protocol
	if protocol == "" {
		protocol = model.ProtocolUsenet
	}
	placement := snapshot.placement
	create := tx.Catalog.GrabDecision.Create().SetItemID(snapshot.anchorItem(d)).SetSlot(placement.SlotDefinitionID).
		SetTitleSlotID(placement.ID).SetItemSlotIds(snapshot.payloadSlots(d.Episodes)).SetGainItemSlotIds(snapshot.payloadSlots(d.Gain)).
		SetReleaseKey(j.Key).SetIndexerID(j.IndexerID).SetTitle(j.Release.Title).SetProtocol(string(protocol)).SetSource(source).
		SetVerdict(verdict).SetCodes(codes).SetFindings(findings).SetQuality(d.Quality.Quality).SetScore(d.Score).
		SetProfileID(placement.QualityProfileID).SetProfileGeneration(snapshot.profileGen).SetSlotVersion(version)
	if j.selectable() || verdict == grabdecision.VerdictGrabbed {
		create.SetRankKey(model.RankKey(d.Key))
	}
	if d.Verdict == evaluate.Deferred {
		create.SetUntil(d.Until.UTC())
	}
	if j.download != nil {
		create.SetDownloadID(j.download.ID)
	}
	return create.Exec(ctx)
}

// ResolveArgs is the TV resolve job of EVL-077 and §5.3, per
// TitleSlot and season. Due is part of the arguments, as for movies.
type ResolveArgs struct {
	TitleSlotID      int64 `json:"titleSlotId"`
	SeasonID         int64 `json:"seasonId"`
	Due              int64 `json:"due"`
	PolicyGeneration int   `json:"policyGeneration,omitempty"`
}

func (ResolveArgs) Kind() string { return "tv_pending_resolve" }

// ScheduleResolve enqueues the TV resolve job at due, rounded up to the
// next second.
func (s *Search) ScheduleResolve(ctx context.Context, tx *store.Tx, titleSlotID, seasonID int64, due time.Time) error {
	generation, due := evaluation.HoldPolicySchedule(ctx, due)
	args := ResolveArgs{PolicyGeneration: generation, TitleSlotID: titleSlotID, SeasonID: seasonID, Due: due.Unix() + 1}
	if generation > 0 {
		_, err := s.db.Queue.InsertTx(ctx, tx.SQL, args, &river.InsertOpts{
			ScheduledAt: time.Unix(args.Due, 0).UTC(), UniqueOpts: river.UniqueOpts{ByArgs: true},
		})
		return err
	}

	var placement, season, dueSecond any = args.TitleSlotID, args.SeasonID, args.Due
	if tx.IsPostgres() {
		placement, season = strconv.FormatInt(args.TitleSlotID, 10), strconv.FormatInt(args.SeasonID, 10)
		dueSecond = strconv.FormatInt(args.Due, 10)
	}
	match := river.NewJobListParams().Kinds(args.Kind()).First(1).States(
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable, rivertype.JobStateScheduled,
	).Where(`args ->> 'titleSlotId' = @placement AND args ->> 'seasonId' = @season AND args ->> 'due' = @due AND args ->> 'policyGeneration' IS NULL`,
		river.NamedArgs{"placement": placement, "season": season, "due": dueSecond})
	existing, err := s.db.Queue.JobListTx(ctx, tx.SQL, match)
	if err != nil || len(existing.Jobs) > 0 {
		return err
	}
	_, err = s.db.Queue.InsertTx(ctx, tx.SQL, args, &river.InsertOpts{ScheduledAt: time.Unix(args.Due, 0).UTC()})
	return err
}

// WakeFold rechecks holds under their surviving season and title slot.
func (s *Search) WakeFold(ctx context.Context, tx *store.Tx, seriesID int64) error {
	seasons := item.HasContainerWith(entity.ParentIDEQ(seriesID))
	if err := s.ResolveHolds(ctx, tx, tx.Catalog.PendingGrab.Query().Where(pendinggrab.HasItemWith(seasons))); err != nil {
		return err
	}
	queued, err := tx.Catalog.SearchIntent.Query().Where(searchintent.HasItemWith(seasons),
		searchintent.StateEQ(searchintent.StateQueued)).Exist(ctx)
	if err != nil || !queued {
		return err
	}
	_, err = s.db.Queue.InsertTx(ctx, tx.SQL, managed.SearchQueueDispatchArgs{}, nil)
	return err
}

// ResolveHolds schedules the TV resolve job of each (TitleSlot, season)
// with a matching hold, due now (EVL-079).
func (s *Search) ResolveHolds(ctx context.Context, tx *store.Tx, query *ent.PendingGrabQuery) error {
	holds, err := query.Where(pendinggrab.TitleSlotIDNotNil(), pendinggrab.SeasonIDNotNil()).All(ctx)
	if err != nil {
		return err
	}
	now := time.Now()
	seen := map[[2]int64]bool{}
	for _, hold := range holds {
		key := [2]int64{*hold.TitleSlotID, *hold.SeasonID}
		if seen[key] {
			continue
		}
		seen[key] = true
		if err := s.ScheduleResolve(ctx, tx, key[0], key[1], now); err != nil {
			return err
		}
	}
	return nil
}

// ResolveItemSlotHolds re-evaluates at once the holds covering any of
// the ItemSlots (EVL-079): after an import, a failed or terminated grab, or
// a monitoring change touching them. A failed grab's release is then
// blocklisted, so the best remaining hold is grabbed without a new search.
func (s *Search) ResolveItemSlotHolds(ctx context.Context, tx *store.Tx, itemSlotIDs ...int64) error {
	if len(itemSlotIDs) == 0 {
		return nil
	}
	slots, err := tx.Catalog.ItemSlot.Query().Where(itemslot.IDIn(itemSlotIDs...)).
		WithItem(func(q *ent.ItemQuery) { q.WithEpisodeInfo() }).All(ctx)
	if err != nil {
		return err
	}
	var seasons []predicate.PendingGrab
	for _, slot := range slots {
		if info := slot.Edges.Item.Edges.EpisodeInfo; info != nil {
			seasons = append(seasons, pendinggrab.And(pendinggrab.TitleSlotIDEQ(slot.TitleSlotID), pendinggrab.SeasonIDEQ(info.SeasonID)))
		}
	}
	if len(seasons) == 0 {
		return nil
	}
	return s.ResolveHolds(ctx, tx, tx.Catalog.PendingGrab.Query().Where(pendinggrab.Or(seasons...)))
}

type ResolveWorker struct {
	river.WorkerDefaults[ResolveArgs]
	search *Search
}

// Work re-evaluates the season's holds on the current state and commits the
// winners (EVL-078, §5.3). Holds and the job are durable (EVL-080).
func (w *ResolveWorker) Work(ctx context.Context, job *river.Job[ResolveArgs]) error {
	key := "autograb:tv:" + strconv.FormatInt(job.Args.TitleSlotID, 10) + ":" + strconv.FormatInt(job.Args.SeasonID, 10)
	fence, err := w.search.db.Claim(ctx, key, job.JobRow)
	if err != nil {
		return err
	}
	return store.Complete(ctx, w.search.db, fence, job, func(tx *store.Tx) error {
		_, err := w.search.Autograb(ctx, tx, job.Args.TitleSlotID, job.Args.SeasonID, grabdecision.SourceResolve, nil, time.Now())
		return err
	})
}
