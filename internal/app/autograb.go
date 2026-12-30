package app

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/seeding"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/rank"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Automatic grabbing for movies (04-evaluation §3.12–3.17, §5.1, §5.3).
//
// autograb is the grab transaction of EVL-093 for one movie slot. It runs
// inside the caller's fenced transaction, which on SQLite begins immediate
// and therefore serialises with every other writer. It first updates the
// slot's GrabSlot row (the row lock on PostgreSQL), then reads the slot's
// holders, holds and blocklist and evaluates every candidate inside that
// transaction. The version comparison of EVL-093 step 2 is therefore always
// "changed": the incumbents are always the committed ones, so a second job
// racing on the same slot sees the first job's Download as an InFlight
// holder and cannot grab again (04-evaluation §5.4).

// fallbackTTL expires Fallback holds (EVL-079). GrabDecision rows are
// kept for decisionRetention and pruned by the evaluation.history
// housekeeper (EVL-099).
const fallbackTTL = 24 * time.Hour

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

// grabCandidate is one release offered to automatic grabbing.
type grabCandidate struct {
	key       string // stored result ID, "managed:<indexer>:<key>"
	indexerID string
	release   acquisition.Release // carries the NZB link with the API key removed
	source    pendinggrab.Source
	firstSeen time.Time
	hold      *ent.PendingGrab // the existing hold for this release, if any
}

func newGrabCandidate(key, indexerID string, release acquisition.Release, source pendinggrab.Source, firstSeen time.Time) grabCandidate {
	return grabCandidate{key: key, indexerID: indexerID, release: release, source: source, firstSeen: firstSeen.UTC()}
}

// judged is one evaluated candidate.
type judged struct {
	*grabCandidate
	decision evaluate.Decision
	extra    []string // grab refusals beyond the evaluation
	matched  bool
}

func (j *judged) selectable() bool {
	return j.matched && len(j.extra) == 0 &&
		(j.decision.Verdict == evaluate.Accept || j.decision.Verdict == evaluate.Deferred)
}

// autograbResult reports what one grab transaction did.
type autograbResult struct {
	Grabbed *ent.Download
	Held    string // release key of the Delay hold, if any
	DueAt   time.Time
}

// autograb evaluates the offered releases together with the slot's holds,
// selects the best (EVL-083 to EVL-088; one movie Item, so selection is the
// rank order), grabs it through the interactive grab path, persists holds
// and decisions, and schedules the resolve job at the next due time.
//
// clientSpace is the download client's free space, sampled by the caller
// before the transaction so no network call runs while it is open.
func (app *App) autograb(ctx context.Context, tx *store.Tx, movieID int64, source grabdecision.Source, offered []grabCandidate, clientSpace evaluate.Space, now time.Time) (autograbResult, error) {
	var result autograbResult
	now = now.UTC()
	movie, err := catalogrow.MovieByID(ctx, tx.Catalog, movieID)
	if ent.IsNotFound(err) {
		return result, nil
	}
	if err != nil || !movie.Monitored {
		return result, err // adopted movies are read-only
	}
	slot := movie.Slot
	version, err := lockGrabSlot(ctx, tx, movie.ID, slot)
	if err != nil {
		return result, err
	}
	if _, err := tx.Catalog.PendingGrab.Delete().Where(pendinggrab.ItemIDEQ(movie.ID), pendinggrab.SlotEQ(slot),
		pendinggrab.ExpiresAtLT(now)).Exec(ctx); err != nil {
		return result, err
	}
	pool, err := candidatePool(ctx, tx.Catalog, movie.ID, slot, offered)
	if err != nil || len(pool) == 0 {
		return result, err
	}
	eval, err := loadMovieEvaluation(ctx, app.releaseParser, tx.Catalog, movie, evaluate.Automatic)
	if err != nil {
		return result, err
	}
	if err := eval.loadSpace(ctx, tx.Catalog, clientSpace); err != nil {
		return result, err
	}
	if eval.compiled == nil {
		// Without a slot profile nothing is accepted; the search and RSS
		// verdicts already explain ProfileMissing.
		_, err := tx.Catalog.PendingGrab.Delete().Where(pendinggrab.ItemIDEQ(movie.ID), pendinggrab.SlotEQ(slot)).Exec(ctx)
		return result, err
	}
	policy, err := loadDelayPolicy(ctx, tx.Catalog, slot, eval.profile)
	if err != nil {
		return result, err
	}

	torrentEnabled, err := torrenttransport.Configured(ctx, tx.Catalog)
	if err != nil {
		return result, err
	}

	// Stages 0–5b for every candidate, then the slot's hold window (EVL-075)
	// over the acceptable ones, then stage 5c.
	judgedAll := make([]*judged, 0, len(pool))
	var window time.Time
	for _, c := range pool {
		opt := eval.options
		opt.Mode, opt.Explain, opt.Now = evaluate.Mode(c.source), true, now
		opt.PreferTorrent = policy.PreferTorrent()
		r := evaluation.EvaluateRelease(c.key, c.indexerID, c.release)
		target := downloads.TorrentEvaluationTarget(ctx, eval.target, r.Protocol)
		j := &judged{grabCandidate: c, decision: eval.compiled.Evaluate(ctx, r, target, opt)}
		j.matched = matched(j.decision)
		switch {
		case r.Protocol == string(model.ProtocolTorrent) && !torrentEnabled:
			j.extra = append(j.extra, acquisition.TorrentClientUnavailable)
		case c.release.Download == "":
			j.extra = append(j.extra, UntrustedNZBOrigin)
		}
		if j.selectable() {
			start := evaluate.WindowStart(c.release.PublishedAt, c.firstSeen)
			if window.IsZero() || start.Before(window) {
				window = start
			}
		}
		judgedAll = append(judgedAll, j)
	}
	for _, j := range judgedAll {
		if j.selectable() {
			opt := eval.options
			opt.Mode, opt.Explain, opt.Now = evaluate.Mode(j.source), true, now
			j.decision = eval.compiled.Timing(j.decision, evaluation.EvaluateRelease(j.key, j.indexerID, j.release), eval.target, policy, window, opt)
		}
	}

	// Stage 6: rank the accepted and deferred candidates. The best one is
	// grabbed, or holds the slot while it is deferred (EVL-087).
	var pooled []*judged
	var keys []rank.Key
	for _, j := range judgedAll {
		if j.selectable() {
			pooled = append(pooled, j)
			keys = append(keys, j.decision.Key)
		}
	}
	order := rank.Order(keys, rank.MovieKeys)
	var winner *judged
	verdicts := map[*judged]grabdecision.Verdict{}
	params := map[*judged]map[string]any{}
	for _, p := range order {
		j := pooled[p.Index]
		if winner != nil {
			verdicts[j] = grabdecision.VerdictFallback
			code := evaluate.SupersededBy
			if winner.decision.Verdict == evaluate.Deferred {
				code = evaluate.HeldBy
			}
			_, key := rank.Compare(winner.decision.Key, j.decision.Key, rank.MovieKeys)
			params[j] = map[string]any{"code": string(code), "releaseId": winner.key, "key": string(key)}
			continue
		}
		if j.decision.Verdict == evaluate.Deferred {
			winner = j
			verdicts[j] = grabdecision.VerdictHeld
			continue
		}
		grabbed := model.Release{ID: j.key, Title: j.release.Title, Protocol: model.ReleaseProtocol(protocolOf(j.release.Protocol)),
			NZBURL: j.release.Download, SizeBytes: j.release.Size, Matched: true, Accepted: true,
			Reasons: j.decision.Reasons(), Evaluation: eval.record(j.decision),
			LibraryGeneration: eval.libraryGen, ProfileGeneration: eval.profileGen}
		if grabbed.Protocol == model.ProtocolTorrent {
			grabbed.Seed = seeding.PolicyFromAttributes(j.release.Attributes)
		}
		row, _, err := app.startGrab(ctx, tx, movie.ID, grabbed, "")
		switch {
		case errors.Is(err, errTorrentNotConfigured):
			j.extra = append(j.extra, acquisition.TorrentClientUnavailable)
		case errors.Is(err, errDownloadExists):
			j.extra = append(j.extra, DownloadExists)
		case errors.Is(err, errReleaseBlocked):
			j.extra = append(j.extra, string(evaluate.Blocklisted))
		case err != nil:
			return result, err
		default:
			winner, result.Grabbed = j, row
			verdicts[j] = grabdecision.VerdictGrabbed
			if err := writeReleaseDecision(ctx, tx, movie, releasedecision.SourceGrab, j.indexerID, grabbed, &row.ID); err != nil {
				return result, err
			}
		}
	}

	for _, j := range judgedAll {
		if !j.matched {
			// Unmatched releases keep no hold and no decision (EVL-099).
			if err := deleteHold(ctx, tx, j.hold); err != nil {
				return result, err
			}
			continue
		}
		verdict, ok := verdicts[j]
		if !ok || len(j.extra) > 0 {
			verdict = grabdecision.VerdictRejected
		}
		switch verdict {
		case grabdecision.VerdictHeld:
			result.Held, result.DueAt = j.key, j.decision.Until
			err = saveHold(ctx, tx, movie.ID, slot, j, pendinggrab.ReasonDelay, delayParams(j.decision), window, j.decision.Until, nil)
		case grabdecision.VerdictFallback:
			expires := now.Add(fallbackTTL)
			if j.hold != nil && j.hold.Reason == pendinggrab.ReasonFallback && j.hold.ExpiresAt != nil {
				expires = *j.hold.ExpiresAt
			}
			err = saveHold(ctx, tx, movie.ID, slot, j, pendinggrab.ReasonFallback, params[j], window, expires, &expires)
		default:
			err = deleteHold(ctx, tx, j.hold)
		}
		if err != nil {
			return result, err
		}
		if err := recordDecision(ctx, tx, eval, movie.ID, slot, version, source, j, verdict, params[j], result.Grabbed); err != nil {
			return result, err
		}
	}
	if result.Held != "" {
		if err := app.scheduleResolve(ctx, tx, movie.ID, slot, result.DueAt); err != nil {
			return result, err
		}
	}
	return result, publishChange(ctx, tx, "items", "grab_decisions", movie.APIID(), "updated", version)
}

// matched reports whether the release reached stage 3: early exits at
// intake, parse and match are not about this movie (EVL-097, EVL-099).
func matched(d evaluate.Decision) bool {
	return !slices.ContainsFunc(d.Findings, func(f evaluate.Finding) bool {
		return f.Outcome == evaluate.Fail &&
			(f.Stage == evaluate.StageIntake || f.Stage == evaluate.StageParse || f.Stage == evaluate.StageMatch)
	})
}

// lockGrabSlot bumps the slot version (EVL-093 steps 1 and 5) and returns it.
func lockGrabSlot(ctx context.Context, tx *store.Tx, movieID int64, slot string) (int64, error) {
	updated, err := tx.Catalog.GrabSlot.Update().Where(grabslot.ItemIDEQ(movieID), grabslot.SlotEQ(slot)).AddVersion(1).Save(ctx)
	if err != nil {
		return 0, err
	}
	if updated == 0 {
		row, err := tx.Catalog.GrabSlot.Create().SetItemID(movieID).SetSlot(slot).Save(ctx)
		if err != nil {
			return 0, err
		}
		return row.Version, nil
	}
	row, err := tx.Catalog.GrabSlot.Query().Where(grabslot.ItemIDEQ(movieID), grabslot.SlotEQ(slot)).Only(ctx)
	if err != nil {
		return 0, err
	}
	return row.Version, nil
}

// candidatePool merges the slot's holds with the offered releases. An
// offered release refreshes its hold's snapshot and keeps its first-seen
// time.
func candidatePool(ctx context.Context, client *ent.Client, movieID int64, slot string, offered []grabCandidate) ([]*grabCandidate, error) {
	holds, err := client.PendingGrab.Query().Where(pendinggrab.ItemIDEQ(movieID), pendinggrab.SlotEQ(slot)).
		Order(ent.Asc(pendinggrab.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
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
	return pool, nil
}

func delayParams(d evaluate.Decision) map[string]any {
	for _, f := range d.Findings {
		if f.Code == evaluate.Delay && f.Outcome == evaluate.Defer {
			return map[string]any{"code": string(evaluate.Delay), "until": f.Params["until"],
				"protocol": f.Params["protocol"], "delaySeconds": f.Params["delaySeconds"]}
		}
	}
	return nil
}

func saveHold(ctx context.Context, tx *store.Tx, movieID int64, slot string, j *judged, reason pendinggrab.Reason,
	params map[string]any, window, due time.Time, expires *time.Time) error {
	if j.hold != nil {
		update := tx.Catalog.PendingGrab.UpdateOneID(j.hold.ID).SetTitle(j.release.Title).SetRelease(j.release).
			SetSource(j.source).SetReason(reason).SetReasonParams(params).SetWindowStart(window).SetDueAt(due)
		if expires != nil {
			update.SetExpiresAt(*expires)
		} else {
			update.ClearExpiresAt()
		}
		return update.Exec(ctx)
	}
	return tx.Catalog.PendingGrab.Create().SetItemID(movieID).SetSlot(slot).SetReleaseKey(j.key).SetIndexerID(j.indexerID).
		SetTitle(j.release.Title).SetRelease(j.release).SetSource(j.source).SetReason(reason).SetReasonParams(params).
		SetFirstSeenAt(j.firstSeen).SetWindowStart(window).SetDueAt(due).SetNillableExpiresAt(expires).Exec(ctx)
}

func deleteHold(ctx context.Context, tx *store.Tx, hold *ent.PendingGrab) error {
	if hold == nil {
		return nil
	}
	err := tx.Catalog.PendingGrab.DeleteOneID(hold.ID).Exec(ctx)
	if ent.IsNotFound(err) {
		return nil
	}
	return err
}

func recordDecision(ctx context.Context, tx *store.Tx, eval *movieEvaluation, movieID int64, slot string, version int64,
	source grabdecision.Source, j *judged, verdict grabdecision.Verdict, selection map[string]any, grabbed *ent.Download) error {
	d := j.decision
	record := eval.record(d)
	codes := append(d.Reasons(), j.extra...)
	findings := record.Findings
	if selection != nil {
		codes = append(codes, selection["code"].(string))
		findings = append(findings, model.EvaluationFinding{Stage: string(evaluate.StageSelection),
			Code: selection["code"].(string), Outcome: string(evaluate.Defer), Params: selection})
	}
	protocol := j.release.Protocol
	if protocol == "" {
		protocol = model.ProtocolUsenet
	}
	create := tx.Catalog.GrabDecision.Create().SetItemID(movieID).SetSlot(slot).SetReleaseKey(j.key).
		SetIndexerID(j.indexerID).SetTitle(j.release.Title).SetProtocol(string(protocol)).SetSource(source).
		SetVerdict(verdict).SetCodes(codes).SetFindings(findings).SetQuality(d.Quality.Quality).SetScore(d.Score).
		SetProfileID(eval.profile.ID).SetProfileVersion(eval.profile.Version).SetSlotVersion(version)
	if j.selectable() || verdict == grabdecision.VerdictGrabbed {
		create.SetRankKey(model.RankKey(d.Key))
	}
	if d.Verdict == evaluate.Deferred {
		create.SetUntil(d.Until.UTC())
	}
	if verdict == grabdecision.VerdictGrabbed && grabbed != nil {
		create.SetDownloadID(grabbed.ID)
	}
	return create.Exec(ctx)
}

// pendingResolveArgs is the resolve job of EVL-077 and §5.3. Due is part of
// the arguments, so a hold due earlier than a scheduled resolve gets its own
// job; a run that finds nothing due reschedules for the next due time.
type pendingResolveArgs struct {
	ItemID int64  `json:"itemId"`
	Slot   string `json:"slot"`
	Due    int64  `json:"due"`
}

func (pendingResolveArgs) Kind() string { return "pending_resolve" }

// scheduleResolve enqueues the resolve job at due, rounded up to the next
// second so that it never runs before the hold is releasable.
func (app *App) scheduleResolve(ctx context.Context, tx *store.Tx, movieID int64, slot string, due time.Time) error {
	args := pendingResolveArgs{ItemID: movieID, Slot: slot, Due: due.Unix() + 1}
	var movie, dueSecond any = args.ItemID, args.Due
	if tx.IsPostgres() {
		movie, dueSecond = strconv.FormatInt(args.ItemID, 10), strconv.FormatInt(args.Due, 10)
	}
	match := river.NewJobListParams().Kinds(args.Kind()).First(1).States(
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable, rivertype.JobStateScheduled,
	).Where(`args ->> 'itemId' = @movie AND args ->> 'slot' = @slot AND args ->> 'due' = @due`,
		river.NamedArgs{"movie": movie, "slot": args.Slot, "due": dueSecond})
	existing, err := app.store.Queue.JobListTx(ctx, tx.SQL, match)
	if err != nil || len(existing.Jobs) > 0 {
		return err
	}
	_, err = app.store.Queue.InsertTx(ctx, tx.SQL, args, &river.InsertOpts{ScheduledAt: time.Unix(args.Due, 0).UTC()})
	return err
}

type pendingResolveWorker struct {
	river.WorkerDefaults[pendingResolveArgs]
	app *App
}

func (app *App) addAutograbWorkers(workers *river.Workers) {
	river.AddWorker(workers, &pendingResolveWorker{app: app})
	river.AddWorker(workers, &tvPendingResolveWorker{app: app})
}

// Work re-evaluates the slot's holds on the current state and commits the
// winner (EVL-078, §5.3). Delay does not depend on RSS ticks or in-memory
// timers: the job and the holds are durable (EVL-080).
func (w *pendingResolveWorker) Work(ctx context.Context, job *river.Job[pendingResolveArgs]) error {
	fence, err := w.app.store.Claim(ctx, "autograb:"+strconv.FormatInt(job.Args.ItemID, 10)+":"+job.Args.Slot, job.JobRow)
	if err != nil {
		return err
	}
	movie, err := catalogrow.MovieByID(ctx, w.app.store.Catalog, job.Args.ItemID)
	if ent.IsNotFound(err) {
		return river.JobCancel(err)
	}
	if err != nil {
		return err
	}
	clientSpace := w.app.downloadSpace(ctx)
	ctx = w.app.withTorrentSpace(ctx)
	return store.Complete(ctx, w.app.store, fence, job, func(tx *store.Tx) error {
		_, err := w.app.autograb(ctx, tx, movie.ID, grabdecision.SourceResolve, nil, clientSpace, time.Now())
		return err
	})
}

// promoteFallback re-evaluates a movie slot at once when a grab for it
// failed and the slot holds unexpired Fallback holds (EVL-079; #44
// decision 4). It queues the slot's resolve job due now, in the failing
// transaction: the job re-runs the grab transaction on the holds, where the
// failed Download no longer holds the slot and its release is blocklisted,
// so the best remaining hold is grabbed through startGrab without waiting
// for the next RSS or search run. Holds still expire after fallbackTTL.
func (app *App) promoteFallback(ctx context.Context, tx *store.Tx, movieID int64, now time.Time) error {
	movie, err := catalogrow.MovieByID(ctx, tx.Catalog, movieID)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil || !movie.Monitored {
		return err
	}
	held, err := tx.Catalog.PendingGrab.Query().Where(pendinggrab.ItemIDEQ(movie.ID), pendinggrab.SlotEQ(movie.Slot),
		pendinggrab.ReasonEQ(pendinggrab.ReasonFallback), pendinggrab.ExpiresAtGT(now.UTC())).Exist(ctx)
	if err != nil || !held {
		return err
	}
	return app.scheduleResolve(ctx, tx, movie.ID, movie.Slot, now.UTC())
}
