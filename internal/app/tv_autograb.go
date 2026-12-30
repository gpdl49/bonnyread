package app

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

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/seeding"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Automatic grabbing for TV (04-evaluation §3.12–3.17, §5.1, §5.3).
//
// autograbTV is the TV grab transaction of EVL-093 for one TitleSlot and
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
	// TVCommitUnsupported: the selected release cannot be committed
	// automatically yet (a pack or a torrent). Selection then picks the best
	// alternative for its Items.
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

// withAutomaticTVEvaluation marks a context as the server's own TV grab
// transaction, which runs without a principal.
func withAutomaticTVEvaluation(ctx context.Context) context.Context {
	return context.WithValue(ctx, automaticTVEvaluationKey{}, true)
}

func automaticTVEvaluation(ctx context.Context) bool {
	marked, _ := ctx.Value(automaticTVEvaluationKey{}).(bool)
	return marked
}

// tvJudged is one evaluated TV candidate.
type tvJudged struct {
	*grabCandidate
	decision evaluate.Decision
	timed    evaluate.Decision // the stage 5 decision selection starts from
	extra    []string          // grab refusals beyond the evaluation
	window   time.Time
	verdict  grabdecision.Verdict
	params   map[string]any // the selection finding of a Fallback hold
	download *ent.Download
}

func (j *tvJudged) selectable() bool {
	d := j.decision
	return d.Matched && len(j.extra) == 0 && len(d.Gain) > 0 && len(d.Episodes) > 0 &&
		(d.Verdict == evaluate.Accept || d.Verdict == evaluate.Deferred)
}

// tvAutograbResult reports what one TV grab transaction did.
type tvAutograbResult struct {
	Grabbed []*ent.Download
	Held    []string // release keys of Delay holds
	DueAt   time.Time
}

// autograbTVEpisode runs the TV grab transaction for the TitleSlot and
// season of an episode ItemSlot; it is the entry point for episode searches.
func (app *App) autograbTVEpisode(ctx context.Context, tx *store.Tx, itemSlotID int64, source grabdecision.Source,
	offered []grabCandidate, now time.Time) (tvAutograbResult, error) {
	slot, err := tx.Catalog.ItemSlot.Query().Where(itemslot.IDEQ(itemSlotID)).
		WithItem(func(q *ent.ItemQuery) { q.WithEpisodeInfo() }).Only(ctx)
	if ent.IsNotFound(err) {
		return tvAutograbResult{}, nil
	}
	if err != nil {
		return tvAutograbResult{}, err
	}
	info := slot.Edges.Item.Edges.EpisodeInfo
	if info == nil {
		return tvAutograbResult{}, nil
	}
	return app.autograbTV(ctx, tx, slot.TitleSlotID, info.SeasonID, source, offered, now)
}

// autograbTV evaluates the offered releases together with the holds of one
// TitleSlot and season, selects the best combination, grabs the selected
// accepted releases, persists holds and decisions, and schedules the
// resolve job at the next due time.
func (app *App) autograbTV(ctx context.Context, tx *store.Tx, titleSlotID, seasonID int64, source grabdecision.Source,
	offered []grabCandidate, now time.Time) (tvAutograbResult, error) {
	var result tvAutograbResult
	now = now.UTC()
	ctx = withAutomaticTVEvaluation(ctx)
	ofSeason := []predicate.PendingGrab{pendinggrab.TitleSlotIDEQ(titleSlotID), pendinggrab.SeasonIDEQ(seasonID)}
	snapshot, err := readTVSeasonEvaluation(ctx, app.releaseParser, tx.Catalog, titleSlotID, seasonID, now, "")
	var refusal *httpapi.Problem
	if errors.As(err, &refusal) {
		// The season is no longer eligible (unmonitored, renumbered, not a
		// standard series): nothing can be grabbed and its holds are void.
		_, err := tx.Catalog.PendingGrab.Delete().Where(ofSeason...).Exec(ctx)
		return result, err
	}
	if err != nil {
		return result, err
	}
	slotIDs := make([]int64, 0, len(snapshot.slotByNumber))
	for _, id := range snapshot.slotByNumber {
		slotIDs = append(slotIDs, id)
	}
	slices.Sort(slotIDs)
	// EVL-093 steps 1 and 5: bump every ItemSlot of the season first, so a
	// racing transaction serialises behind this one and then sees its
	// Downloads as InFlight incumbents (04-evaluation §5.4).
	if err := downloadrow.LockItemSlots(ctx, tx.Catalog, slotIDs...); err != nil {
		return result, err
	}
	version, err := tvSlotVersion(ctx, tx.Catalog, slotIDs)
	if err != nil {
		return result, err
	}
	if _, err := tx.Catalog.PendingGrab.Delete().Where(append(ofSeason, pendinggrab.ExpiresAtLT(now))...).Exec(ctx); err != nil {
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
	policy, err := loadTVDelayPolicy(ctx, tx.Catalog, snapshot.placement)
	if err != nil {
		return result, err
	}
	if root, err := tx.Catalog.RootFolder.Get(ctx, snapshot.rootID); err == nil {
		if issue, free := inspectRoot(root); issue == "" {
			snapshot.target.FreeSpace = []evaluate.Space{{Location: "library", Available: free}}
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
		j := &tvJudged{grabCandidate: c}
		row := indexers[c.indexerID]
		if row == nil {
			j.decision = evaluate.Decision{ReleaseID: c.key, Matched: c.hold != nil}
			j.extra = append(j.extra, IndexerUnavailable)
		} else {
			snapshot.options = tvOptions(base, c.source, now)
			j.decision = snapshot.evaluate(ctx, row, c.release)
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
		start := evaluate.WindowStart(j.release.PublishedAt, j.firstSeen)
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
		j.decision = snapshot.compiled.Timing(j.decision, evaluation.EvaluateRelease(j.key, j.indexerID, j.release),
			snapshot.releaseTarget(j.release.Title), policy, j.window, opt)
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
			byID[j.key] = j
			j.decision, j.verdict, j.params = j.timed, "", nil
			if j.hold != nil && !slices.ContainsFunc(offered, func(o grabCandidate) bool { return o.key == j.key }) {
				held = append(held, j.timed)
			} else {
				batch = append(batch, j.timed)
			}
		}
		selections := evaluate.SelectTV(batch, held, 0)
		refused := false
		for _, s := range selections {
			j := byID[s.Decision.ReleaseID]
			if j == nil {
				continue
			}
			switch {
			case s.Selected && s.Decision.Verdict == evaluate.Accept:
				row, code, err := app.commitTVGrab(ctx, tx, snapshot, indexers[j.indexerID], j)
				if err != nil {
					return result, err
				}
				if code != "" {
					j.extra = append(j.extra, code)
					refused = true
					continue
				}
				j.download, j.verdict, j.params = row, grabdecision.VerdictGrabbed, nil
				result.Grabbed = append(result.Grabbed, row)
				committedIDs = append(committedIDs, j.key)
				for _, episode := range j.decision.Episodes {
					committed[episode] = j.key
				}
			case s.Decision.Verdict == evaluate.Deferred:
				j.verdict, j.params = grabdecision.VerdictHeld, nil
			case s.Fallback:
				j.verdict, j.params = grabdecision.VerdictFallback, selectionParams(s.Decision)
			}
			j.decision.Findings, j.decision.SelectionFallback = s.Decision.Findings, s.Decision.SelectionFallback
		}
		if !refused {
			break
		}
	}

	for _, j := range judgedAll {
		if !j.decision.Matched {
			// Unmatched releases keep no hold and no decision (EVL-099).
			if err := deleteHold(ctx, tx, j.hold); err != nil {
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
			result.Held = append(result.Held, j.key)
			if result.DueAt.IsZero() || j.decision.Until.Before(result.DueAt) {
				result.DueAt = j.decision.Until
			}
			err = saveTVHold(ctx, tx, snapshot, j, pendinggrab.ReasonDelay, delayParams(j.decision), j.decision.Until, nil)
		case grabdecision.VerdictFallback:
			expires := now.Add(fallbackTTL)
			if j.hold != nil && j.hold.Reason == pendinggrab.ReasonFallback && j.hold.ExpiresAt != nil {
				expires = *j.hold.ExpiresAt
			}
			err = saveTVHold(ctx, tx, snapshot, j, pendinggrab.ReasonFallback, j.params, expires, &expires)
		default:
			err = deleteHold(ctx, tx, j.hold)
		}
		if err != nil {
			return result, err
		}
		if err := recordTVDecision(ctx, tx, snapshot, version, source, j, verdict); err != nil {
			return result, err
		}
	}
	if len(result.Held) > 0 {
		if err := app.scheduleTVResolve(ctx, tx, titleSlotID, seasonID, result.DueAt); err != nil {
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
func mergeCandidates(holds []*ent.PendingGrab, offered []grabCandidate) []*grabCandidate {
	var pool []*grabCandidate
	byKey := map[string]*grabCandidate{}
	for _, h := range holds {
		c := newGrabCandidate(h.ReleaseKey, h.IndexerID, h.Release, h.Source, h.FirstSeenAt)
		c.hold = h
		byKey[c.key] = &c
		pool = append(pool, &c)
	}
	for _, o := range offered {
		if prior, ok := byKey[o.key]; ok {
			prior.release, prior.source = o.release, o.source
			continue
		}
		c := o
		byKey[c.key] = &c
		pool = append(pool, &c)
	}
	return pool
}

func tvIndexers(ctx context.Context, client *ent.Client, pool []*grabCandidate) (map[string]*ent.Indexer, error) {
	ids := make([]string, 0, len(pool))
	for _, c := range pool {
		ids = append(ids, c.indexerID)
	}
	rows, err := client.Indexer.Query().Where(indexer.IDIn(ids...), indexer.DriverEQ(indexer.DriverNewznab)).All(ctx)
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
func (app *App) commitTVGrab(ctx context.Context, tx *store.Tx, snapshot *tvSeasonEvaluation, row *ent.Indexer, j *tvJudged) (*ent.Download, string, error) {
	d := j.decision
	if row == nil {
		return nil, IndexerUnavailable, nil
	}
	if d.FullSeason || len(d.Episodes) > 1 {
		return app.commitTVPackGrab(ctx, tx, snapshot, row, j)
	}
	torrent := j.release.Protocol == model.ProtocolTorrent
	if len(d.Episodes) != 1 || (j.release.Protocol != "" && j.release.Protocol != model.ProtocolUsenet && !torrent) {
		return nil, TVCommitUnsupported, nil
	}
	slotID := snapshot.slotByNumber[d.Episodes[0]]
	if slotID == 0 {
		return nil, TVSlotNotAcquirable, nil
	}
	// A Download of the same release for this series that is still
	// fetching takes the slot as a new target (EVL-091).
	attached, err := tx.AttachTVGrab(ctx, slotID, j.key)
	if code, err := tvClaimRefusal(err, true); code != "" || err != nil {
		return nil, code, err
	}
	if attached != nil {
		return attached, "", app.tvTargetAttached(ctx, tx, attached, slotID, "")
	}
	release := model.Release{ID: j.key, Title: j.release.Title, Protocol: model.ProtocolUsenet,
		SizeBytes: j.release.Size, Matched: true, Accepted: true, Reasons: d.Reasons()}
	var download *ent.Download
	var created bool
	var torrentTarget string
	if torrent {
		link, err := safeTVTorrentURL(row, j.release.Download)
		if err != nil {
			return nil, UntrustedNZBOrigin, nil
		}
		release.Protocol, release.NZBURL = model.ProtocolTorrent, link
		release.Seed = seeding.PolicyFromAttributes(j.release.Attributes)
		claim, err := tvTorrentClaim(ctx, tx.Catalog, release)
		var refused *httpapi.Problem
		switch {
		case errors.Is(err, errTorrentNotConfigured), errors.As(err, &refused):
			return nil, acquisition.TorrentClientUnavailable, nil
		case err != nil:
			return nil, "", err
		}
		torrentTarget = claim.Target
		download, created, err = tx.ClaimTVTorrentGrab(ctx, slotID, release, claim)
		if code, err := tvClaimRefusal(err, created); code != "" || err != nil {
			return nil, code, err
		}
	} else {
		link, err := safeTVNZBURL(row, j.release.Download)
		if err != nil {
			return nil, UntrustedNZBOrigin, nil
		}
		release.NZBURL = link
		download, created, err = tx.ClaimTVGrab(ctx, slotID, release)
		if code, err := tvClaimRefusal(err, created); code != "" || err != nil {
			return nil, code, err
		}
	}
	if torrentTarget == "" {
		if err := app.captureNZBFastTarget(ctx, tx, download); err != nil {
			return nil, "", err
		}
	}
	if err := publishTVDownload(ctx, tx, download, "created"); err != nil {
		return nil, "", err
	}
	if _, err := app.enqueue(ctx, tx, workArgs{Action: tvSubmitAction, Target: download.ID, Owner: app.server.OwnerName,
		TorrentTarget: torrentTarget, UsenetTarget: download.UsenetTarget}, 0); err != nil {
		return nil, "", err
	}
	slot, err := tx.Catalog.ItemSlot.Get(ctx, slotID)
	if err != nil {
		return nil, "", err
	}
	return download, "", notifyTVDownload(ctx, tx, contract.Grabbed, download, slot, "", nil)
}

// tvTargetAttached publishes and announces a slot attached to an existing
// Download (EVL-091, TargetAttached). The Download is already submitted, so
// no submit job follows.
func (app *App) tvTargetAttached(ctx context.Context, tx *store.Tx, row *ent.Download, slotID int64, requester string) error {
	if err := publishTVDownload(ctx, tx, row, "target_attached"); err != nil {
		return err
	}
	slot, err := tx.Catalog.ItemSlot.Get(ctx, slotID)
	if err != nil {
		return err
	}
	return notifyTVDownload(ctx, tx, contract.Grabbed, row, slot, requester, nil)
}

// tvClaimRefusal maps a TV grab claim's outcome to a refusal code; an
// unexpected error is returned as is.
func tvClaimRefusal(err error, created bool) (string, error) {
	switch {
	case errors.Is(err, store.ErrTVSlotBusy):
		return TVSlotBusy, nil
	case errors.Is(err, store.ErrTVReleaseUsed), errors.Is(err, store.ErrTVDownloadRestored):
		return DownloadExists, nil
	case errors.Is(err, store.ErrTVReleaseInvalid):
		return UntrustedNZBOrigin, nil
	case errors.Is(err, store.ErrTVSlotNotEligible), errors.Is(err, store.ErrTVMonitoringRootUnavailable),
		errors.Is(err, store.ErrTVMonitoringSlotUnavailable), errors.Is(err, store.ErrTVMonitoringProfileUnavailable),
		errors.Is(err, store.ErrTVMonitoringPathInvalid), errors.Is(err, store.ErrTVRootKindMismatch), errors.Is(err, store.ErrTVRootSlotMismatch):
		return TVSlotNotAcquirable, nil
	case err != nil:
		return "", err
	case !created:
		return DownloadExists, nil
	}
	return "", nil
}

func (snapshot *tvSeasonEvaluation) payloadSlots(episodes []int) []int64 {
	out := make([]int64, 0, len(episodes))
	for _, episode := range episodes {
		if id := snapshot.slotByNumber[episode]; id != 0 {
			out = append(out, id)
		}
	}
	return out
}

// anchorItem is the Item a TV hold or decision row is keyed by: the first
// episode of the release's payload with a catalog Item.
func (snapshot *tvSeasonEvaluation) anchorItem(d evaluate.Decision) int64 {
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

func saveTVHold(ctx context.Context, tx *store.Tx, snapshot *tvSeasonEvaluation, j *tvJudged, reason pendinggrab.Reason,
	params map[string]any, due time.Time, expires *time.Time) error {
	slots := snapshot.payloadSlots(j.decision.Episodes)
	if j.hold != nil {
		update := tx.Catalog.PendingGrab.UpdateOneID(j.hold.ID).SetTitle(j.release.Title).SetRelease(j.release).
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
		SetTitleSlotID(placement.ID).SetSeasonID(snapshot.offer.SeasonID).SetItemSlotIds(slots).
		SetReleaseKey(j.key).SetIndexerID(j.indexerID).SetTitle(j.release.Title).SetRelease(j.release).SetSource(j.source).
		SetReason(reason).SetReasonParams(params).SetFirstSeenAt(j.firstSeen).SetWindowStart(j.window).SetDueAt(due).
		SetNillableExpiresAt(expires).Exec(ctx)
}

func recordTVDecision(ctx context.Context, tx *store.Tx, snapshot *tvSeasonEvaluation, version int64, source grabdecision.Source,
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
	protocol := j.release.Protocol
	if protocol == "" {
		protocol = model.ProtocolUsenet
	}
	placement := snapshot.placement
	create := tx.Catalog.GrabDecision.Create().SetItemID(snapshot.anchorItem(d)).SetSlot(placement.SlotDefinitionID).
		SetTitleSlotID(placement.ID).SetItemSlotIds(snapshot.payloadSlots(d.Episodes)).SetGainItemSlotIds(snapshot.payloadSlots(d.Gain)).
		SetReleaseKey(j.key).SetIndexerID(j.indexerID).SetTitle(j.release.Title).SetProtocol(string(protocol)).SetSource(source).
		SetVerdict(verdict).SetCodes(codes).SetFindings(findings).SetQuality(d.Quality.Quality).SetScore(d.Score).
		SetProfileID(placement.QualityProfileID).SetSlotVersion(version)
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

// tvPendingResolveArgs is the TV resolve job of EVL-077 and §5.3, per
// TitleSlot and season. Due is part of the arguments, as for movies.
type tvPendingResolveArgs struct {
	TitleSlotID int64 `json:"titleSlotId"`
	SeasonID    int64 `json:"seasonId"`
	Due         int64 `json:"due"`
}

func (tvPendingResolveArgs) Kind() string { return "tv_pending_resolve" }

// scheduleTVResolve enqueues the TV resolve job at due, rounded up to the
// next second.
func (app *App) scheduleTVResolve(ctx context.Context, tx *store.Tx, titleSlotID, seasonID int64, due time.Time) error {
	args := tvPendingResolveArgs{TitleSlotID: titleSlotID, SeasonID: seasonID, Due: due.Unix() + 1}
	var placement, season, dueSecond any = args.TitleSlotID, args.SeasonID, args.Due
	if tx.IsPostgres() {
		placement, season = strconv.FormatInt(args.TitleSlotID, 10), strconv.FormatInt(args.SeasonID, 10)
		dueSecond = strconv.FormatInt(args.Due, 10)
	}
	match := river.NewJobListParams().Kinds(args.Kind()).First(1).States(
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable, rivertype.JobStateScheduled,
	).Where(`args ->> 'titleSlotId' = @placement AND args ->> 'seasonId' = @season AND args ->> 'due' = @due`,
		river.NamedArgs{"placement": placement, "season": season, "due": dueSecond})
	existing, err := app.store.Queue.JobListTx(ctx, tx.SQL, match)
	if err != nil || len(existing.Jobs) > 0 {
		return err
	}
	_, err = app.store.Queue.InsertTx(ctx, tx.SQL, args, &river.InsertOpts{ScheduledAt: time.Unix(args.Due, 0).UTC()})
	return err
}

// resolveTVHolds schedules the TV resolve job of each (TitleSlot, season)
// with a matching hold, due now (EVL-079).
func (app *App) resolveTVHolds(ctx context.Context, tx *store.Tx, query *ent.PendingGrabQuery) error {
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
		if err := app.scheduleTVResolve(ctx, tx, key[0], key[1], now); err != nil {
			return err
		}
	}
	return nil
}

// resolveTVItemSlotHolds re-evaluates at once the holds covering any of
// the ItemSlots (EVL-079): after an import, a failed or terminated grab, or
// a monitoring change touching them. A failed grab's release is then
// blocklisted, so the best remaining hold is grabbed without a new search.
func (app *App) resolveTVItemSlotHolds(ctx context.Context, tx *store.Tx, itemSlotIDs ...int64) error {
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
	return app.resolveTVHolds(ctx, tx, tx.Catalog.PendingGrab.Query().Where(pendinggrab.Or(seasons...)))
}

type tvPendingResolveWorker struct {
	river.WorkerDefaults[tvPendingResolveArgs]
	app *App
}

// Work re-evaluates the season's holds on the current state and commits the
// winners (EVL-078, §5.3). Holds and the job are durable (EVL-080).
func (w *tvPendingResolveWorker) Work(ctx context.Context, job *river.Job[tvPendingResolveArgs]) error {
	key := "autograb:tv:" + strconv.FormatInt(job.Args.TitleSlotID, 10) + ":" + strconv.FormatInt(job.Args.SeasonID, 10)
	fence, err := w.app.store.Claim(ctx, key, job.JobRow)
	if err != nil {
		return err
	}
	return store.Complete(ctx, w.app.store, fence, job, func(tx *store.Tx) error {
		_, err := w.app.autograbTV(ctx, tx, job.Args.TitleSlotID, job.Args.SeasonID, grabdecision.SourceResolve, nil, time.Now())
		return err
	})
}
