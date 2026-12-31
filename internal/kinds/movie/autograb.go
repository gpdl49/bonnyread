package movie

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/seeding"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/rank"
	"github.com/gpdl49/bonnyread/internal/domain/library/movieavailability"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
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

const (
	FallbackTTL        = evaluation.FallbackTTL
	DownloadExists     = evaluation.DownloadExists
	UntrustedNZBOrigin = evaluation.UntrustedNZBOrigin
)

// Candidate is one release offered to automatic grabbing.
type Candidate struct {
	key       string // stored result ID, "managed:<indexer>:<key>"
	indexerID string
	Release   acquisition.Release // carries the NZB link with the API key removed
	source    pendinggrab.Source
	FirstSeen time.Time
	hold      *ent.PendingGrab // the existing hold for this release, if any
}

// Key is the stored result identifier.
func (c Candidate) Key() string { return c.key }

func NewCandidate(key, indexerID string, release acquisition.Release, source pendinggrab.Source, firstSeen time.Time) Candidate {
	return Candidate{key: key, indexerID: indexerID, Release: release, source: source, FirstSeen: firstSeen.UTC()}
}

// judged is one evaluated candidate.
type judged struct {
	*Candidate
	decision evaluate.Decision
	extra    []string // grab refusals beyond the evaluation
	matched  bool
	deferred *evaluation.GrabHold
}

func (j *judged) selectable() bool {
	return j.matched && len(j.extra) == 0 &&
		(j.decision.Verdict == evaluate.Accept || j.decision.Verdict == evaluate.Deferred)
}

// AutograbResult reports what one grab transaction did.
type AutograbResult struct {
	Grabbed *ent.Download
	Held    string // release key of the earliest deferred candidate
	DueAt   time.Time
}

// autograb evaluates the offered releases together with the slot's holds,
// selects the best (EVL-083 to EVL-088; one movie Item, so selection is the
// rank order), grabs it through the interactive grab path, persists holds
// and decisions, and schedules the resolve job at the next due time.
//
// clientSpace is the download client's free space, sampled by the caller
// before the transaction so no network call runs while it is open.
func (s *Search) Autograb(ctx context.Context, tx *store.Tx, movieID int64, source grabdecision.Source, offered []Candidate, clientSpace evaluate.Space, now time.Time) (AutograbResult, error) {
	ctx = evaluation.WithCompiledRules(ctx, &s.rules)
	var result AutograbResult
	now = now.UTC()
	movie, err := catalogrow.MovieByID(ctx, tx.Catalog, movieID)
	if ent.IsNotFound(err) {
		return result, nil
	}
	if err != nil || !movie.Monitored || movie.SearchHold {
		return result, err // adopted movies are read-only
	}
	slot := movie.Slot
	version, err := lockGrabSlot(ctx, tx, movie.ID, slot)
	if err != nil {
		return result, err
	}
	if _, err := tx.Catalog.PendingGrab.Delete().Where(pendinggrab.ItemIDEQ(movie.ID), pendinggrab.SlotEQ(slot),
		pendinggrab.ExpiresAtLTE(now)).Exec(ctx); err != nil {
		return result, err
	}
	pool, err := candidatePool(ctx, tx.Catalog, movie.ID, slot, offered)
	if err != nil || len(pool) == 0 {
		return result, err
	}
	eval, err := LoadEvaluation(ctx, s.engine, tx.Catalog, movie, evaluate.Automatic)
	if err != nil {
		return result, err
	}
	if err := eval.loadSpace(ctx, tx.Catalog, clientSpace, s.availableBytes); err != nil {
		return result, err
	}
	if eval.Compiled == nil {
		// Without a slot profile nothing is accepted; the search and RSS
		// verdicts already explain ProfileMissing.
		_, err := tx.Catalog.PendingGrab.Delete().Where(pendinggrab.ItemIDEQ(movie.ID), pendinggrab.SlotEQ(slot)).Exec(ctx)
		return result, err
	}
	policy := eval.Target.Delay

	torrentEnabled, err := torrenttransport.Configured(ctx, tx.Catalog)
	if err != nil {
		return result, err
	}

	// Stages 0–5b for every candidate, then the slot's hold window (EVL-075)
	// over the acceptable ones, then stage 5c.
	judgedAll := make([]*judged, 0, len(pool))
	var window time.Time
	availability, err := movieavailability.ForItem(ctx, tx.Catalog, movie.ID, movie.TitleSlotID, now)
	if err != nil {
		return result, err
	}
	for _, c := range pool {
		opt := eval.options
		opt.Mode, opt.Explain, opt.Now = evaluate.Mode(c.source), true, now
		opt.PreferTorrent = policy.PreferTorrent()
		r := evaluation.EvaluateRelease(c.key, c.indexerID, c.Release)
		target := downloads.TorrentEvaluationTarget(ctx, eval.Target, r.Protocol)
		j := &judged{Candidate: c, decision: eval.Compiled.Evaluate(ctx, r, target, opt)}
		j.matched = matched(j.decision)
		if c.Release.Download == "" {
			j.extra = append(j.extra, UntrustedNZBOrigin)
		}
		if j.selectable() {
			start := evaluate.WindowStart(c.Release.PublishedAt, c.FirstSeen)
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
			j.decision = eval.Compiled.Timing(j.decision, evaluation.EvaluateRelease(j.key, j.indexerID, j.Release), eval.Target, policy, window, opt)
			if j.selectable() && !availability.Available {
				j.decision.Verdict = evaluate.Deferred
				wake := availability.WakeAt()
				if wake.After(j.decision.Until) {
					j.decision.Until = wake
				}
				j.decision.Findings = append(j.decision.Findings, evaluate.Finding{
					Stage: evaluate.StageTiming, Code: evaluate.Availability, Outcome: evaluate.Defer,
					Params: map[string]any{"until": availability.On, "minimumAvailability": string(availability.Minimum)},
				})
			}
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
		j.deferred, err = s.movieGrabHold(ctx, tx, j, torrentEnabled, now)
		if err != nil {
			return result, err
		}
		if j.deferred != nil {
			j.deferred.LimitLifetime(j.FirstSeen)
			if !j.deferred.ExpiresAt.After(now) {
				j.extra = append(j.extra, "HoldExpired")
				continue
			}
			j.decision = j.deferred.Defer(j.decision)
			verdicts[j] = grabdecision.VerdictHeld
			continue
		}
		grabbed := model.Release{ID: j.key, Title: j.Release.Title, Protocol: model.ReleaseProtocol(ProtocolOf(j.Release.Protocol)),
			NZBURL: j.Release.Download, SizeBytes: j.Release.Size, Matched: true, Accepted: true,
			Reasons: j.decision.Reasons(), Evaluation: eval.record(j.decision), Metadata: evaluation.ReleaseMetadata(j.Release, j.decision),
			LibraryGeneration: eval.libraryGen, ProfileGeneration: eval.profileGen}
		if grabbed.Protocol == model.ProtocolTorrent {
			grabbed.Seed = seeding.PolicyFromAttributes(j.Release.Attributes)
		}
		row, _, err := s.StartGrab(ctx, tx, movie.ID, grabbed, "")
		switch {
		case errors.Is(err, s.refusals.TorrentNotConfigured):
			j.extra = append(j.extra, acquisition.TorrentClientUnavailable)
		case errors.Is(err, downloads.ErrIncumbentChanged):
			j.extra = append(j.extra, "IncumbentChanged")
			if source != grabdecision.SourceResolve {
				if err := s.ScheduleResolve(ctx, tx, movie.ID, slot, now); err != nil {
					return result, err
				}
			}
		case errors.Is(err, s.refusals.DownloadExists):
			j.extra = append(j.extra, DownloadExists)
		case errors.Is(err, s.refusals.ReleaseBlocked):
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
			if err := evaluation.DeleteHold(ctx, tx, j.hold); err != nil {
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
			if result.DueAt.IsZero() || j.decision.Until.Before(result.DueAt) {
				result.Held, result.DueAt = j.key, j.decision.Until
			}
			reason, holdParams := pendinggrab.ReasonDelay, evaluation.DelayParams(j.decision)
			var expires *time.Time
			if j.deferred != nil {
				reason, holdParams, expires = j.deferred.Reason, j.deferred.Params(), &j.deferred.ExpiresAt
			}
			err = saveHold(ctx, tx, movie.ID, slot, j, reason, holdParams, window, j.decision.Until, expires)
		case grabdecision.VerdictFallback:
			expires := now.Add(FallbackTTL)
			if j.hold != nil && j.hold.Reason == pendinggrab.ReasonFallback && j.hold.ExpiresAt != nil {
				expires = *j.hold.ExpiresAt
			}
			err = saveHold(ctx, tx, movie.ID, slot, j, pendinggrab.ReasonFallback, params[j], window, expires, &expires)
		default:
			err = evaluation.DeleteHold(ctx, tx, j.hold)
		}
		if err != nil {
			return result, err
		}
		if err := recordDecision(ctx, tx, eval, movie.ID, slot, version, source, j, verdict, params[j], result.Grabbed); err != nil {
			return result, err
		}
	}
	if result.Held != "" {
		if err := s.ScheduleResolve(ctx, tx, movie.ID, slot, result.DueAt); err != nil {
			return result, err
		}
	}
	return result, store.PublishChange(ctx, tx, "items", "grab_decisions", movie.APIID(), "updated", version)
}

// movieGrabHold runs only on an otherwise accepted automatic candidate.
func (s *Search) movieGrabHold(ctx context.Context, tx *store.Tx, j *judged, torrentEnabled bool, now time.Time) (*evaluation.GrabHold, error) {
	if j.Release.Protocol == model.ProtocolTorrent {
		if !torrentEnabled {
			return evaluation.ClientHold(now, acquisition.TorrentClientUnavailable, j.hold), nil
		}
		if qbittorrent.Magnet(j.Release.Download) {
			return nil, nil
		}
	} else if s.usenetTarget() == "" {
		return evaluation.ClientHold(now, "ClientUnavailable", j.hold), nil
	}
	row, err := tx.Catalog.Indexer.Get(ctx, j.indexerID)
	if ent.IsNotFound(err) {
		return nil, nil // Legacy movie releases have no managed grab quota.
	}
	if err != nil {
		return nil, err
	}
	reset, err := s.managed.GrabBudgetReset(ctx, tx, row)
	if err != nil || reset.IsZero() {
		return nil, err
	}
	return evaluation.BudgetHold(reset), nil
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
func candidatePool(ctx context.Context, client *ent.Client, movieID int64, slot string, offered []Candidate) ([]*Candidate, error) {
	holds, err := client.PendingGrab.Query().Where(pendinggrab.ItemIDEQ(movieID), pendinggrab.SlotEQ(slot)).
		Order(ent.Asc(pendinggrab.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	var pool []*Candidate
	byKey := map[string]*Candidate{}
	for _, h := range holds {
		c := NewCandidate(h.ReleaseKey, h.IndexerID, h.Release, h.Source, h.FirstSeenAt)
		c.hold = h
		byKey[c.key] = &c
		pool = append(pool, &c)
	}
	for _, o := range offered {
		if prior, ok := byKey[o.key]; ok {
			prior.Release, prior.source = o.Release, o.source
			continue
		}
		c := o
		byKey[c.key] = &c
		pool = append(pool, &c)
	}
	return pool, nil
}

func saveHold(ctx context.Context, tx *store.Tx, movieID int64, slot string, j *judged, reason pendinggrab.Reason,
	params map[string]any, window, due time.Time, expires *time.Time) error {
	if j.hold != nil {
		update := tx.Catalog.PendingGrab.UpdateOneID(j.hold.ID).SetTitle(j.Release.Title).SetRelease(j.Release).
			SetSource(j.source).SetReason(reason).SetReasonParams(params).SetWindowStart(window).SetDueAt(due)
		if expires != nil {
			update.SetExpiresAt(*expires)
		} else {
			update.ClearExpiresAt()
		}
		return update.Exec(ctx)
	}
	return tx.Catalog.PendingGrab.Create().SetItemID(movieID).SetSlot(slot).SetReleaseKey(j.key).SetIndexerID(j.indexerID).
		SetTitle(j.Release.Title).SetRelease(j.Release).SetSource(j.source).SetReason(reason).SetReasonParams(params).
		SetFirstSeenAt(j.FirstSeen).SetWindowStart(window).SetDueAt(due).SetNillableExpiresAt(expires).Exec(ctx)
}

func recordDecision(ctx context.Context, tx *store.Tx, eval *Evaluation, movieID int64, slot string, version int64,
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
	protocol := j.Release.Protocol
	if protocol == "" {
		protocol = model.ProtocolUsenet
	}
	create := tx.Catalog.GrabDecision.Create().SetItemID(movieID).SetSlot(slot).SetReleaseKey(j.key).
		SetIndexerID(j.indexerID).SetTitle(j.Release.Title).SetProtocol(string(protocol)).SetSource(source).
		SetVerdict(verdict).SetCodes(codes).SetFindings(findings).SetQuality(d.Quality.Quality).SetScore(d.Score).
		SetProfileID(eval.Profile.ID).SetProfileVersion(eval.Profile.Version).SetProfileGeneration(eval.profileGen).SetSlotVersion(version)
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

// PendingResolveArgs is the resolve job of EVL-077 and §5.3. Due is part of
// the arguments, so a hold due earlier than a scheduled resolve gets its own
// job; a run that finds nothing due reschedules for the next due time.
type PendingResolveArgs struct {
	ItemID           int64  `json:"itemId"`
	Slot             string `json:"slot"`
	Due              int64  `json:"due"`
	PolicyGeneration int    `json:"policyGeneration,omitempty"`
}

func (PendingResolveArgs) Kind() string { return "pending_resolve" }

// scheduleResolve enqueues the resolve job at due, rounded up to the next
// second so that it never runs before the hold is releasable.
func (s *Search) ScheduleResolve(ctx context.Context, tx *store.Tx, movieID int64, slot string, due time.Time) error {
	generation, due := evaluation.HoldPolicySchedule(ctx, due)
	args := PendingResolveArgs{PolicyGeneration: generation, ItemID: movieID, Slot: slot, Due: due.Unix() + 1}
	if generation > 0 {
		_, err := s.store.Queue.InsertTx(ctx, tx.SQL, args, &river.InsertOpts{
			ScheduledAt: time.Unix(args.Due, 0).UTC(), UniqueOpts: river.UniqueOpts{ByArgs: true},
		})
		return err
	}

	var movie, dueSecond any = args.ItemID, args.Due
	if tx.IsPostgres() {
		movie, dueSecond = strconv.FormatInt(args.ItemID, 10), strconv.FormatInt(args.Due, 10)
	}
	match := river.NewJobListParams().Kinds(args.Kind()).First(1).States(
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable, rivertype.JobStateScheduled,
	).Where(`args ->> 'itemId' = @movie AND args ->> 'slot' = @slot AND args ->> 'due' = @due AND args ->> 'policyGeneration' IS NULL`,
		river.NamedArgs{"movie": movie, "slot": args.Slot, "due": dueSecond})
	existing, err := s.store.Queue.JobListTx(ctx, tx.SQL, match)
	if err != nil || len(existing.Jobs) > 0 {
		return err
	}
	_, err = s.store.Queue.InsertTx(ctx, tx.SQL, args, &river.InsertOpts{ScheduledAt: time.Unix(args.Due, 0).UTC()})
	return err
}

type pendingResolveWorker struct {
	river.WorkerDefaults[PendingResolveArgs]
	service *Search
}

// Work re-evaluates the slot's holds on the current state and commits the
// winner (EVL-078, §5.3). Delay does not depend on RSS ticks or in-memory
// timers: the job and the holds are durable (EVL-080).
func (w *pendingResolveWorker) Work(ctx context.Context, job *river.Job[PendingResolveArgs]) error {
	fence, err := w.service.store.Claim(ctx, "autograb:"+strconv.FormatInt(job.Args.ItemID, 10)+":"+job.Args.Slot, job.JobRow)
	if err != nil {
		return err
	}
	movie, err := catalogrow.MovieByID(ctx, w.service.store.Catalog, job.Args.ItemID)
	if ent.IsNotFound(err) {
		return river.JobCancel(err)
	}
	if err != nil {
		return err
	}
	clientSpace := w.service.downloadSpace(ctx)
	ctx = w.service.withTorrentSpace(ctx)
	return store.Complete(ctx, w.service.store, fence, job, func(tx *store.Tx) error {
		_, err := w.service.Autograb(ctx, tx, movie.ID, grabdecision.SourceResolve, nil, clientSpace, w.service.clock())
		return err
	})
}

// promoteFallback re-evaluates a movie slot at once when a grab for it
// failed and the slot holds unexpired Fallback holds (EVL-079; #44
// decision 4). It queues the slot's resolve job due now, in the failing
// transaction: the job re-runs the grab transaction on the holds, where the
// failed Download no longer holds the slot and its release is blocklisted,
// so the best remaining hold is grabbed through startGrab without waiting
// for the next RSS or search run. Holds still expire after FallbackTTL.
func (s *Search) PromoteFallback(ctx context.Context, tx *store.Tx, movieID int64, now time.Time) error {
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
	return s.ScheduleResolve(ctx, tx, movie.ID, movie.Slot, now.UTC())
}
func (s *Search) RegisterResolve(r *registry.Registrar) error {
	return registry.Job(r, &pendingResolveWorker{service: s}, registry.JobOptions{})
}

func (s *Search) ResolveWorker() *pendingResolveWorker {
	return &pendingResolveWorker{service: s}
}
