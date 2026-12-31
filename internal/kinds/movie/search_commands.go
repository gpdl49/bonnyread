package movie

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"context"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/library/monitoring"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func (s *Search) Create(ctx context.Context, tx *store.Tx, principal access.Principal, itemID string) (string, error) {
	id, err := strconv.ParseInt(itemID, 10, 64)
	if err != nil {
		return "", problem(404, "not_found", "Movie not found")
	}
	item, err := catalogrow.MovieByID(ctx, tx.Catalog, id)
	if err != nil {
		return "", notFound(err, "Movie not found")
	}
	if err := moviecatalog.Authorize(ctx, tx.Catalog, principal, "library:execute:search", item); err != nil {
		return "", err
	}
	if !item.Monitored {
		return "", s.refusals.AdoptedReadOnly()
	}
	if err := monitoring.ClearSearchHold(ctx, tx, item.ItemSlotID); err != nil {
		return "", err
	}
	searchID, err := uuid.NewV7()
	if err != nil {
		return "", err
	}
	if err := tx.Catalog.Search.Create().SetID(searchID.String()).SetItemID(item.ID).Exec(ctx); err != nil {
		return "", err
	}
	requester := principal.UserID
	if _, err := s.enqueue(ctx, tx, workflow.Args{Action: "search", ItemID: item.ID, Target: searchID.String(), Owner: s.owner(), Requester: requester}, 0); err != nil {
		return "", err
	}
	slots, err := managed.ItemSlotDefinitions(ctx, tx, item.ID)
	if err != nil {
		return "", err
	}
	if err := managed.RecordUserSearch(ctx, tx, item.ID, slots, searchID.String(), requester, s.clock()); err != nil {
		return "", err
	}
	return searchID.String(), nil
}

func (s *Search) Grab(ctx context.Context, tx *store.Tx, principal access.Principal, searchID, resultID string, clientSpace evaluate.Space) (*rivertype.JobRow, error) {
	search, err := tx.Catalog.Search.Get(ctx, searchID)
	if err != nil {
		return nil, notFound(err, "Search not found")
	}
	item, err := catalogrow.MovieByID(ctx, tx.Catalog, search.ItemID)
	if err != nil {
		return nil, notFound(err, "Movie not found")
	}
	if err := moviecatalog.Authorize(ctx, tx.Catalog, principal, "library:execute:grab", item); err != nil {
		return nil, err
	}
	if !item.Monitored {
		return nil, s.refusals.AdoptedReadOnly()
	}
	if time.Since(search.CreatedAt) > time.Hour {
		return nil, problem(422, "search_expired", "Start a new search before grabbing a release")
	}
	torrentEnabled, err := torrenttransport.Configured(ctx, tx.Catalog)
	if err != nil {
		return nil, err
	}
	releases := search.Releases
	if id := managed.ManagedResultIndexer(resultID); id != "" {
		releases, err = managed.ManagedSearchResults(ctx, tx.Catalog, search.ID, id, torrentEnabled)
		if err != nil {
			return nil, err
		}
	} else if search.State != "succeeded" {
		return nil, problem(409, "conflict", "Search results are unavailable")
	}
	index := slices.IndexFunc(releases, func(release model.Release) bool { return release.ID == resultID })
	if index < 0 {
		return nil, problem(404, "not_found", "Release not found")
	}
	candidate := releases[index]
	if candidate.Protocol == model.ProtocolTorrent && !torrentEnabled {
		return nil, s.refusals.TorrentNotConfigured
	}
	existing, err := tx.Catalog.Download.Query().Where(download.HasTargetsWith(downloadtarget.ItemIDEQ(search.ItemID), downloadtarget.OutcomeNEQ(downloadtarget.OutcomeSuperseded)), download.ReleaseIDEQ(resultID)).Exist(ctx)
	if err != nil {
		return nil, err
	}
	if existing && candidate.Accepted {
		blocked, err := downloads.ReleaseBlocked(ctx, tx.Catalog, candidate, "")
		if err != nil {
			return nil, err
		}
		if !blocked {
			return nil, problem(409, "conflict", "A Download already tracks this release")
		}
	}
	candidate, err = s.evaluateGrab(ctx, tx, item, candidate, clientSpace, torrentEnabled)
	if err != nil {
		return nil, err
	}
	if err := monitoring.ClearSearchHold(ctx, tx, item.ItemSlotID); err != nil {
		return nil, err
	}
	row, job, err := s.StartGrab(ctx, tx, search.ItemID, candidate, principal.UserID)
	if errors.Is(err, downloads.ErrIncumbentChanged) {
		if scheduleErr := s.ScheduleResolve(ctx, tx, item.ID, item.Slot, s.clock()); scheduleErr != nil {
			return nil, scheduleErr
		}
		return nil, workflow.CommitGrabRefusal(problem(409, "conflict", err.Error()))
	}
	if err != nil {
		return nil, err
	}
	if err := writeReleaseDecision(ctx, tx, item, releasedecision.SourceGrab, "", candidate, &row.ID); err != nil {
		return nil, err
	}
	return job, nil
}

// startGrab is the one grab path for interactive and automatic grabs: it
// re-checks the blocklist (EVL-058), creates the Download and enqueues its
// submission in the caller's transaction. requester is empty for automatic
// grabs.
func (s *Search) StartGrab(ctx context.Context, tx *store.Tx, movieID int64, candidate model.Release, requester string) (*ent.Download, *rivertype.JobRow, error) {
	var clientTarget string
	var obligation *model.SeedObligation
	if candidate.Protocol == model.ProtocolTorrent {
		// Client selection (DLD-023) orders the torrent clients.
		indexer, err := managed.ReleaseIndexer(ctx, tx.Catalog, candidate.ID)
		if err != nil {
			return nil, nil, err
		}
		clients, err := torrenttransport.SelectClients(ctx, tx.Catalog, candidate.Protocol, dlclient.Routing{
			Override: acquisition.ClientHint(indexer),
		})
		if err != nil {
			return nil, nil, err
		}
		if len(clients) == 0 {
			return nil, nil, s.refusals.TorrentNotConfigured
		}
		clientTarget = clients[0].Target
		candidate.Seed = acquisition.ApplySeedPolicy(indexer, candidate.Seed, false)
		captured := downloads.CaptureSeedObligation(candidate.Seed, clients[0].Settings)
		obligation = &captured
	}
	// The blocklist may have grown since the search was evaluated (EVL-058).
	blocked, err := downloads.ReleaseBlocked(ctx, tx.Catalog, candidate, "")
	if err != nil {
		return nil, nil, err
	}
	if blocked {
		return nil, nil, s.refusals.ReleaseBlocked
	}
	projection, err := moviecatalog.RefreshMovie(ctx, tx, movieID)
	if err != nil {
		return nil, nil, err
	}
	if projection.ItemSlotID == 0 {
		return nil, nil, moviecatalog.ErrMovieHasNoSlot
	}
	if err := downloadrow.LockItemSlots(ctx, tx.Catalog, projection.ItemSlotID); err != nil {
		return nil, nil, err
	}
	replacement, err := downloads.InspectGrabReplacement(ctx, tx, candidate.ID, projection.ItemSlotID)
	if err != nil {
		return nil, nil, err
	}
	// A Download of the same release for this movie that is still fetching
	// takes the slot as a new target instead of a second grab (EVL-091).
	attached, added, err := downloadrow.AttachDownloadTargets(ctx, tx.Catalog, candidate.ID, projection.ItemSlotID)
	if err != nil {
		return nil, nil, err
	}
	if attached != nil && len(added) > 0 {
		row, job, err := s.movieTargetAttached(ctx, tx, attached, requester)
		if err != nil {
			return nil, nil, err
		}
		return row, job, workflow.CommitReplacement(ctx, tx, replacement, row, s.store, movieID, s.owner, s.enqueue)
	}
	existing, err := tx.Catalog.Download.Query().Where(download.HasTargetsWith(downloadtarget.ItemIDEQ(movieID), downloadtarget.OutcomeNEQ(downloadtarget.OutcomeSuperseded)), download.ReleaseIDEQ(candidate.ID)).Exist(ctx)
	if err != nil {
		return nil, nil, err
	}
	if existing {
		return nil, nil, s.refusals.DownloadExists
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, nil, err
	}
	create := tx.Catalog.Download.Create().SetID(id.String()).SetReleaseID(candidate.ID).
		SetReleaseTitle(candidate.Title).SetNzbURL(candidate.NZBURL).SetReleaseMetadata(candidate.Metadata)
	if candidate.SizeBytes > 0 {
		create.SetReleaseSizeBytes(candidate.SizeBytes)
	}
	if obligation != nil {
		create.SetTorrentTarget(clientTarget).SetSeedObligation(obligation)
		if candidate.Seed != nil {
			create.SetNillablePrivate(candidate.Seed.Private)
		}
	} else if usenetTarget := s.usenetTarget(); usenetTarget != "" {
		create.SetUsenetTarget(usenetTarget)
	}
	row, err := create.Save(ctx)
	if err != nil {
		return nil, nil, err
	}
	if _, err := downloadrow.AddDownloadTargets(ctx, tx.Catalog, row.ID, projection.ItemSlotID); err != nil {
		return nil, nil, err
	}
	if err := workflow.CommitReplacement(ctx, tx, replacement, row, s.store, movieID, s.owner, s.enqueue); err != nil {
		return nil, nil, err
	}
	if err := store.PublishChange(ctx, tx, "activity", "download", row.ID, "created", row.Version); err != nil {
		return nil, nil, err
	}
	if err := downloads.PublishDownload(ctx, tx, contract.Grabbed, row, requester, "", Slot, nil, ""); err != nil {
		return nil, nil, err
	}
	job, err := s.enqueue(ctx, tx, workflow.Args{Action: "submit", ItemID: movieID, Target: row.ID, Owner: s.owner(), Requester: requester, TorrentTarget: clientTarget, UsenetTarget: row.UsenetTarget}, 0)
	if err != nil {
		return nil, nil, err
	}
	return row, job, nil
}

// movieTargetAttached publishes and announces a target attached to an
// existing Download (EVL-091, TargetAttached) and returns that Download's
// submit job; no new submission is enqueued. A Download whose submit job is
// no longer listed is reported as already tracked.
func (s *Search) movieTargetAttached(ctx context.Context, tx *store.Tx, row *ent.Download, requester string) (*ent.Download, *rivertype.JobRow, error) {
	if err := store.PublishChange(ctx, tx, "activity", "download", row.ID, "target_attached", row.Version); err != nil {
		return nil, nil, err
	}
	if err := downloads.PublishDownload(ctx, tx, contract.Grabbed, row, requester, "", Slot, nil, ""); err != nil {
		return nil, nil, err
	}
	jobs, err := s.store.Queue.JobListTx(ctx, tx.SQL, river.NewJobListParams().Kinds((workflow.Args{}).Kind()).First(1).Where(
		`args ->> 'action' = @action AND args ->> 'target' = @target`,
		river.NamedArgs{"action": "submit", "target": row.ID}))
	if err != nil {
		return nil, nil, err
	}
	if len(jobs.Jobs) == 0 {
		if requester == "" {
			// The client can still be fetching after River prunes the
			// original submit job. Automatic callers need only the row.
			return row, nil, nil
		}
		return nil, nil, s.refusals.DownloadExists
	}
	return row, jobs.Jobs[0], nil
}

func (s *Search) StartAutomaticSearch(ctx context.Context, tx *store.Tx, intent *ent.SearchIntent, _ *ent.ItemSlot, _ time.Time) (string, string, error) {
	return s.dispatch(ctx, tx, intent, false)
}

func (s *Search) StartBacklogSearch(ctx context.Context, tx *store.Tx, intent *ent.SearchIntent, _ *ent.ItemSlot, _ time.Time) (string, string, error) {
	return s.dispatch(ctx, tx, intent, true)
}

func (s *Search) dispatch(ctx context.Context, tx *store.Tx, intent *ent.SearchIntent, backlog bool) (string, string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", "", err
	}
	searchID := id.String()
	if err := tx.Catalog.Search.Create().SetID(searchID).SetItemID(intent.ItemID).Exec(ctx); err != nil {
		return "", "", err
	}
	_, err = s.enqueue(ctx, tx, workflow.Args{Action: "search", ItemID: intent.ItemID, Target: searchID,
		Owner: s.owner(), Automatic: true, Backlog: backlog}, 0)
	return searchID, "", err
}

func notFound(err error, detail string) error {
	if ent.IsNotFound(err) {
		return problem(404, "not_found", detail)
	}
	return err
}
