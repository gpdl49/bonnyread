package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/metainfo"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackdownload"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

var (
	ErrPackUnavailable    = errors.New("TV pack recommendation unavailable")
	ErrPackTargetsChanged = errors.New("the slots this pack would fill changed")
	ErrPackStale          = errors.New("TV pack recommendation is stale")
	ErrPackRestored       = errors.New("TV pack reservation was restored without its release URL")
)

type PackRecommendationRef struct {
	JobID           int64
	SearchCreatedAt time.Time
	ReleaseID       string
}

// PreparePackGrab is the internal entry point for a selected season result.
// It records one Download with its pack provenance and its gain targets
// (D30). The work transaction does not publish a grab event or enqueue work.
func (s *Search) PreparePackGrab(ctx context.Context, ref PackRecommendationRef, principal access.Principal) (row *ent.Download, created bool, err error) {
	err = s.db.Transact(ctx, func(tx *store.Tx) error {
		row, created, err = s.PreparePackGrabTx(ctx, tx, ref, principal)
		return err
	})
	return row, created, err
}

// PreparePackGrabTx prepares the pack grab inside the caller's transaction.
func (s *Search) PreparePackGrabTx(ctx context.Context, tx *store.Tx, ref PackRecommendationRef, principal access.Principal) (*ent.Download, bool, error) {
	jobID, releaseID := ref.JobID, ref.ReleaseID
	indexerID := managed.ManagedResultIndexer(releaseID)
	requester := principal.UserID
	if jobID <= 0 || ref.SearchCreatedAt.IsZero() || indexerID == "" || requester == "" || principal.TOTPEnrolmentRequired {
		return nil, false, ErrPackUnavailable
	}
	prior, err := tx.Catalog.TVPackDownload.Query().Where(tvpackdownload.SearchJobIDEQ(jobID),
		tvpackdownload.SearchCreatedAtEQ(ref.SearchCreatedAt), tvpackdownload.HasDownloadWith(download.ReleaseIDEQ(releaseID))).Only(ctx)
	if err == nil {
		if valueOf(prior.RequesterID) != requester {
			return nil, false, ErrPackUnavailable
		}
		if _, err := s.AuthorizePackGrab(ctx, tx.Catalog, prior.TitleSlotID, prior.RootFolderID, requester); err != nil {
			return nil, false, err
		}
		row, err := downloadrow.ReadTVPack(ctx, tx.Catalog, prior.DownloadID)
		if err != nil {
			return nil, false, err
		}
		if row.NzbURL == "" {
			return nil, false, ErrPackRestored
		}
		return row, false, nil
	}
	if !ent.IsNotFound(err) {
		return nil, false, err
	}

	job, err := s.db.Queue.JobGetTx(ctx, tx.SQL, jobID)
	if errors.Is(err, rivertype.ErrNotFound) {
		return nil, false, ErrPackUnavailable
	}
	if err != nil {
		return nil, false, err
	}
	var args workflow.Args
	if !job.CreatedAt.Equal(ref.SearchCreatedAt) || job.Kind != args.Kind() || job.State != rivertype.JobStateCompleted ||
		json.Unmarshal(job.EncodedArgs, &args) != nil || args.Action != workflow.TVSeasonSearchAction || args.Requester != requester {
		return nil, false, ErrPackUnavailable
	}
	placement, season, err := SeasonSearchIDs(args)
	if err != nil {
		return nil, false, ErrPackUnavailable
	}
	ctx, err = s.AuthorizePackGrab(ctx, tx.Catalog, placement, args.TVSeasonRoot, requester)
	if err != nil {
		return nil, false, err
	}
	now := time.Now().UTC()
	if !job.CreatedAt.Add(managed.IndexerSearchTTL).After(now) {
		return nil, false, ErrPackStale
	}
	source, err := tx.Catalog.IndexerSearch.Query().Where(indexersearch.SearchIDEQ(PackSearchKey(jobID, job.CreatedAt)),
		indexersearch.IndexerIDEQ(indexerID)).WithIndexer().Only(ctx)
	if ent.IsNotFound(err) {
		return nil, false, ErrPackUnavailable
	}
	if err != nil {
		return nil, false, err
	}
	if !source.ExpiresAt.After(now) {
		return nil, false, ErrPackStale
	}
	idx := slices.IndexFunc(source.Releases, func(r model.Release) bool { return r.ID == releaseID })
	if idx < 0 {
		return nil, false, ErrPackUnavailable
	}
	release := source.Releases[idx]
	if release.TVPack == nil {
		return nil, false, ErrPackUnavailable
	}
	if err := downloadrow.LockItemSlots(ctx, tx.Catalog, tvcatalog.TVPackGainSlots(release.TVPack)...); err != nil {
		if ent.IsNotFound(err) {
			return nil, false, ErrPackStale
		}
		return nil, false, err
	}
	current, err := s.readPackOffer(ctx, tx, placement, season, source.Edges.Indexer, release, "")
	if errors.Is(err, ErrPackTargetsChanged) || err == nil && current.DroppedAtGrab {
		if scheduleErr := s.ScheduleResolve(ctx, tx, placement, season, s.clock()); scheduleErr != nil {
			return nil, false, scheduleErr
		}
	}
	if err != nil {
		return nil, false, err
	}
	release.TVPack = current
	row, err := s.reservePackGrab(ctx, tx, jobID, job.CreatedAt, requester, release)
	if err != nil {
		return nil, false, err
	}
	return row, true, nil
}

// reservePackGrab is shared by automatic and interactive pack reservations.
func (s *Search) reservePackGrab(ctx context.Context, tx *store.Tx, jobID int64, createdAt time.Time, requester string, release model.Release) (*ent.Download, error) {
	gains := tvcatalog.TVPackGainSlots(release.TVPack)
	replacement, dropped, err := downloads.PlanGrabReplacement(ctx, tx, release.ID, gains...)
	if err != nil {
		return nil, err
	}
	if len(dropped) > 0 {
		offer := release.TVPack
		if err := s.ScheduleResolve(ctx, tx, offer.TitleSlotID, offer.SeasonID, s.clock()); err != nil {
			return nil, err
		}
		if len(dropped) == len(gains) {
			// Keep the explicit refusal when this would split a running pack.
			if errors.Is(dropped[gains[0]], downloads.ErrPackPartialReplacement) {
				return nil, downloads.ErrPackPartialReplacement
			}
			return nil, ErrPackTargetsChanged
		}
		for i := range offer.Targets {
			if dropped[offer.Targets[i].ItemSlotID] != nil {
				offer.Targets[i].Gain = false
				offer.Targets[i].Replaces = nil
			}
		}
		offer.DroppedAtGrab = true
	}
	var row *ent.Download
	if release.Protocol == model.ProtocolTorrent {
		claim, err := s.TorrentClaim(ctx, tx.Catalog, release)
		if err != nil {
			return nil, err
		}
		row, err = tvcatalog.ClaimTVTorrentPackGrab(ctx, tx, jobID, createdAt, requester, release, claim, replacement.TargetIDs()...)
		if err != nil {
			return nil, err
		}
		hash := packInfoHash(row)
		if magnetHash, ok := metainfo.MagnetHash(row.NzbURL); ok {
			if hash != "" && hash != magnetHash {
				return nil, ErrPackStale
			}
			hash = magnetHash
		}
		if hash != "" {
			if err := tx.Catalog.DownloadEvent.Create().SetDownloadID(row.ID).SetType(downloads.TorrentAddIdentityEvent).
				SetReason(hash).Exec(ctx); err != nil {
				return nil, err
			}
		}
	} else {
		row, err = tvcatalog.ClaimTVPackGrab(ctx, tx, jobID, createdAt, requester, release, replacement.TargetIDs()...)
		if err != nil {
			return nil, err
		}
		if err := s.captureNZBFastTarget(ctx, tx, row); err != nil {
			return nil, err
		}
	}
	if err := workflow.CommitReplacement(ctx, tx, replacement, row, s.db, 0, s.owner, s.enqueue); err != nil {
		return nil, err
	}
	return row, nil
}

func (s *Search) AuthorizePackGrab(ctx context.Context, catalog *ent.Client, placementID int64, rootID, requester string) (context.Context, error) {
	placement, err := catalog.TitleSlot.Get(ctx, placementID)
	if ent.IsNotFound(err) {
		return ctx, ErrPackStale
	}
	if err != nil {
		return ctx, err
	}
	if placement.RootFolderID != rootID {
		return ctx, ErrPackStale
	}
	groups, err := identity.RootLibraryGroups(ctx, catalog, []string{rootID})
	if err != nil {
		return ctx, err
	}
	target := access.Target{Kind: access.KindTV, LibraryGroups: groups}
	// The supplied principal may have narrower credential scopes. Also load
	// the actual user and assignments inside the writer transaction.
	if err := s.authorize(ctx, GrabPermission, target); err != nil {
		return ctx, err
	}
	return s.currentPackPrincipal(ctx, catalog, requester, target)
}

func (s *Search) currentPackPrincipal(ctx context.Context, catalog *ent.Client, requester string, target access.Target) (context.Context, error) {
	current, err := s.ReloadPackPrincipal(ctx, catalog, requester)
	if err != nil {
		return ctx, err
	}
	return current, s.authorize(current, GrabPermission, target)
}

// PackAuthority is the authority a pack's workers act under: its
// requester's current grant for an interactive grab, or the server's own TV
// grab transaction for an automatic one, which has no principal (EVL-093).
func (s *Search) PackAuthority(ctx context.Context, catalog *ent.Client, pack *ent.TVPackDownload, target access.Target) (context.Context, error) {
	if pack.RequesterID == nil {
		return WithAutomaticEvaluation(ctx), nil
	}
	return s.currentPackPrincipal(ctx, catalog, *pack.RequesterID, target)
}

func (s *Search) ReloadPackPrincipal(ctx context.Context, catalog *ent.Client, requester string) (context.Context, error) {
	user, err := catalog.User.Get(ctx, requester)
	if ent.IsNotFound(err) || err == nil && user.Disabled {
		return ctx, ErrPackUnavailable
	}
	if err != nil {
		return ctx, err
	}
	rows, err := identity.LoadAssignments(ctx, catalog, user.ID)
	if err != nil {
		return ctx, err
	}
	assignments, grants := access.ScopedAssignments(user, rows)
	return s.withPrincipal(ctx, access.Principal{UserID: user.ID, Grants: grants, Assignments: assignments}), nil
}

func (s *Search) RevalidatePackOffer(ctx context.Context, tx *store.Tx, placement, season int64, row *ent.Indexer, release model.Release, ownGrabID string) error {
	_, err := s.readPackOffer(ctx, tx, placement, season, row, release, ownGrabID)
	return err
}

func (s *Search) readPackOffer(ctx context.Context, tx *store.Tx, placement, season int64, row *ent.Indexer, release model.Release, ownGrabID string) (*model.TVPackOffer, error) {
	if !PackIndexerEnabled(ctx, row) || release.TVPack == nil ||
		managed.ManagedResultIndexer(release.ID) != row.ID {
		return nil, ErrPackStale
	}
	link, err := safeTVPackURL(row, release.Protocol, release.NZBURL)
	if err != nil || link != release.NZBURL {
		return nil, ErrPackStale
	}
	snapshot, err := s.ReadSeasonEvaluation(ctx, tx.Catalog, placement, season, s.clock(), ownGrabID)
	if err != nil {
		var refusal *Problem
		if errors.As(err, &refusal) && refusal.Status != 403 {
			return nil, fmt.Errorf("%w: %w", ErrPackStale, err)
		}
		return nil, err
	}
	if ownGrabID != "" {
		if err := s.rebaseReservedPack(ctx, tx.Catalog, snapshot, release.TVPack, ownGrabID, s.clock()); err != nil {
			return nil, err
		}
	}
	offer := snapshot.Offer
	if err := tvcatalog.ValidateTVMonitoringBindings(ctx, tx, model.TVMonitoringInput{RootFolderID: offer.RootID,
		SlotDefinitionID: offer.SlotDefinitionID, QualityProfileID: offer.QualityProfileID, Path: offer.Path}); err != nil {
		return nil, err
	}
	root, err := tx.Catalog.RootFolder.Get(ctx, offer.RootID)
	if err != nil {
		return nil, err
	}
	issue, free := s.inspectRoot(root)
	if issue != "" {
		return nil, ErrPackStale
	}
	snapshot.Target.FreeSpace = []evaluate.Space{{Location: "library", Available: free}}
	if ownGrabID != "" {
		snapshot.Target.MinimumFreeBytes, err = downloads.MinimumFreeBytes(ctx, tx.Catalog)
		if err != nil {
			return nil, err
		}
	}
	old := release.TVPack
	candidate := packEvaluationRelease(release, row)
	if old.DroppedAtGrab {
		snapshot.limitPackGains(old, false)
	}
	decision := snapshot.Evaluate(ctx, row, candidate)
	current := snapshot.PackOffer(decision)
	if decision.ReleaseID == release.ID && current != nil && SamePackOffer(*old, *current) {
		current.Metadata = old.Metadata
		current.PublishedAt, current.Seeders, current.Peers = old.PublishedAt, old.Seeders, old.Peers
		current.DroppedAtGrab = old.DroppedAtGrab
		return current, nil
	}
	// Only a full season may continue with fewer episodes. A range must
	// still pass for every episode it covers (EVL-072).
	if ownGrabID == "" && old.FullSeason && packIncumbentsChanged(decision) {
		// Recompute once for the gains the user selected. A stronger new
		// incumbent or newly recorded file can drop individual slots.
		snapshot.limitPackGains(old, true)
		decision = snapshot.Evaluate(ctx, row, candidate)
		current = snapshot.PackOffer(decision)
		if current == nil {
			return nil, ErrPackTargetsChanged
		}
		footprint := *current
		footprint.Targets = slices.Clone(current.Targets)
		for i := range footprint.Targets {
			if i < len(old.Targets) {
				footprint.Targets[i].Gain = old.Targets[i].Gain
			}
		}
		if !SamePackOffer(*old, footprint) {
			return nil, ErrPackStale
		}
		current.PublishedAt, current.Seeders, current.Peers = old.PublishedAt, old.Seeders, old.Peers
		current.Metadata = old.Metadata
		current.DroppedAtGrab = true
		return current, nil
	}
	return nil, ErrPackStale
}

func packIncumbentsChanged(decision evaluate.Decision) bool {
	return decision.Verdict == evaluate.Accept ||
		slices.ContainsFunc(decision.Findings, func(f evaluate.Finding) bool {
			return f.Stage == evaluate.StageIncumbent && f.Outcome == evaluate.Fail
		})
}

func (snapshot *SeasonEvaluation) limitPackGains(offer *model.TVPackOffer, dropUnavailable bool) {
	season := snapshot.Target.Season
	season.GrabTargets = make(map[int]bool)
	season.DropUnavailable = dropUnavailable
	for _, target := range offer.Targets {
		if target.Gain {
			season.GrabTargets[target.Episode] = true
		}
	}
}

// packEvaluationRelease reconstructs the advertised facts for reservation,
// submission and import. Legacy offers carry only age and peer counts.
func packEvaluationRelease(release model.Release, indexer *ent.Indexer) acquisition.Release {
	meta := release.Metadata
	if meta == nil {
		meta = release.TVPack.Metadata
	}
	if meta == nil {
		meta = &model.ReleaseMetadata{PublishedAt: release.TVPack.PublishedAt,
			Attributes: map[string]string{"seeders": release.TVPack.Seeders, "peers": release.TVPack.Peers}}
	}
	return acquisition.Release{
		Key:   strings.TrimPrefix(release.ID, "managed:"+indexer.ID+":"),
		Title: release.Title, Size: release.SizeBytes, Protocol: release.Protocol, Download: release.NZBURL,
		Priority: indexer.Priority, PublishedAt: meta.PublishedAt, Attributes: meta.Attributes,
	}
}

// PackIndexerEnabled checks the same search and RSS uses as episode grabs.
func PackIndexerEnabled(ctx context.Context, row *ent.Indexer) bool {
	if row == nil || len(acquisition.TVCategories(row)) == 0 {
		return false
	}
	if AutomaticEvaluation(ctx) {
		return row.EnableAutoSearch || row.EnableRss
	}
	return row.EnableInteractiveSearch && (row.Driver == indexer.DriverNewznab || managed.IndexerProtocol(row) == model.ProtocolTorrent)
}

func safeTVPackURL(row *ent.Indexer, protocol model.ReleaseProtocol, link string) (string, error) {
	if protocol != managed.IndexerProtocol(row) {
		return "", ErrPackStale
	}
	if protocol == model.ProtocolTorrent {
		return SafeTorrentURL(row, link)
	}
	if protocol == model.ProtocolUsenet {
		return SafeNZBURL(row, link)
	}
	return "", ErrPackStale
}

func packProtocol(row *ent.Download) model.ReleaseProtocol {
	if row.TorrentTarget != "" {
		return model.ProtocolTorrent
	}
	return model.ProtocolUsenet
}

func SamePackOffer(old, current model.TVPackOffer) bool {
	return old.TitleSlotID == current.TitleSlotID && old.SeasonID == current.SeasonID &&
		old.SeasonNumber == current.SeasonNumber && old.TVDBID == current.TVDBID &&
		old.RootID == current.RootID && old.RootPath == current.RootPath && old.Path == current.Path && old.SlotDefinitionID == current.SlotDefinitionID &&
		old.QualityProfileID == current.QualityProfileID && old.FullSeason == current.FullSeason &&
		slices.EqualFunc(old.Targets, current.Targets, func(a, b model.TVPackTarget) bool {
			return a.ItemSlotID == b.ItemSlotID && a.Episode == b.Episode && a.Gain == b.Gain
		})
}
