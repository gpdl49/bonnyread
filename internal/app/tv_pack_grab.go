package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackdownload"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

var (
	errTVPackUnavailable = errors.New("TV pack recommendation unavailable")
	errTVPackStale       = errors.New("TV pack recommendation is stale")
	errTVPackRestored    = errors.New("TV pack reservation was restored without its release URL")
)

// saveTVPackOffers runs behind the season search's completion fence. Private
// offers use the existing indexer search expiry and backup filtering.
func saveTVPackOffers(ctx context.Context, tx *store.Tx, jobID int64, createdAt time.Time, result tvSeasonSearchResult) error {
	selected := make(map[string]bool, len(result.Selection))
	for _, pick := range result.Selection {
		selected[pick.Decision.ReleaseID] = pick.Selected && pick.Decision.Verdict == evaluate.Accept
	}
	for _, source := range result.Indexers {
		row, err := tx.Catalog.Indexer.Get(ctx, source.IndexerID)
		if ent.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if row.Driver != indexer.DriverNewznab || !row.EnableInteractiveSearch {
			continue
		}
		var offers []model.Release
		for _, candidate := range source.Candidates {
			if candidate.packRelease == nil || !selected[candidate.Decision.ReleaseID] {
				continue
			}
			release := *candidate.packRelease
			link, err := safeTVNZBURL(row, release.NZBURL)
			if err != nil || release.Protocol != model.ProtocolUsenet {
				continue
			}
			release.NZBURL = link
			offers = append(offers, release)
		}
		if len(offers) > 0 {
			if err := tx.Catalog.IndexerSearch.Create().SetSearchID(tvPackSearchKey(jobID, createdAt)).SetIndexerID(row.ID).
				SetExpiresAt(createdAt.Add(managed.IndexerSearchTTL)).SetReleases(offers).SetOutcome(source.Outcome).Exec(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}

func tvPackSearchKey(jobID int64, createdAt time.Time) string {
	return "tv-season:" + strconv.FormatInt(jobID, 10) + ":" + createdAt.UTC().Format(time.RFC3339Nano)
}

// The creation time distinguishes a reused River ID after a logical restore.
type tvPackRecommendationRef struct {
	JobID           int64
	SearchCreatedAt time.Time
	ReleaseID       string
}

// prepareTVPackGrab is the internal entry point for a selected season result.
// It records one Download with its pack provenance and its gain targets
// (D30). The work transaction does not publish a grab event or enqueue work.
func (app *App) prepareTVPackGrab(ctx context.Context, ref tvPackRecommendationRef) (row *ent.Download, created bool, err error) {
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		row, created, err = app.prepareTVPackGrabTx(ctx, tx, ref)
		return err
	})
	return row, created, err
}

// prepareTVPackGrabTx prepares the pack grab inside the caller's transaction.
func (app *App) prepareTVPackGrabTx(ctx context.Context, tx *store.Tx, ref tvPackRecommendationRef) (*ent.Download, bool, error) {
	jobID, releaseID := ref.JobID, ref.ReleaseID
	indexerID := managed.ManagedResultIndexer(releaseID)
	principal := requestPrincipal(ctx)
	requester := principal.UserID
	if jobID <= 0 || ref.SearchCreatedAt.IsZero() || indexerID == "" || requester == "" || principal.TOTPEnrolmentRequired {
		return nil, false, errTVPackUnavailable
	}
	prior, err := tx.Catalog.TVPackDownload.Query().Where(tvpackdownload.SearchJobIDEQ(jobID),
		tvpackdownload.SearchCreatedAtEQ(ref.SearchCreatedAt), tvpackdownload.ReleaseIDEQ(releaseID)).Only(ctx)
	if err == nil {
		if valueOf(prior.RequesterID) != requester {
			return nil, false, errTVPackUnavailable
		}
		if _, err := authorizeTVPackGrab(ctx, tx.Catalog, prior.TitleSlotID, prior.RootFolderID); err != nil {
			return nil, false, err
		}
		row, err := store.ReadTVPack(ctx, tx.Catalog, prior.DownloadID)
		if err != nil {
			return nil, false, err
		}
		if row.NzbURL == "" {
			return nil, false, errTVPackRestored
		}
		return row, false, nil
	}
	if !ent.IsNotFound(err) {
		return nil, false, err
	}

	job, err := app.store.Queue.JobGetTx(ctx, tx.SQL, jobID)
	if errors.Is(err, rivertype.ErrNotFound) {
		return nil, false, errTVPackUnavailable
	}
	if err != nil {
		return nil, false, err
	}
	var args workArgs
	if !job.CreatedAt.Equal(ref.SearchCreatedAt) || job.Kind != args.Kind() || job.State != rivertype.JobStateCompleted ||
		json.Unmarshal(job.EncodedArgs, &args) != nil || args.Action != tvSeasonSearchAction || args.Requester != requester {
		return nil, false, errTVPackUnavailable
	}
	placement, season, err := tvSeasonSearchIDs(args)
	if err != nil {
		return nil, false, errTVPackUnavailable
	}
	ctx, err = authorizeTVPackGrab(ctx, tx.Catalog, placement, args.TVSeasonRoot)
	if err != nil {
		return nil, false, err
	}
	now := time.Now().UTC()
	if !job.CreatedAt.Add(managed.IndexerSearchTTL).After(now) {
		return nil, false, errTVPackStale
	}
	source, err := tx.Catalog.IndexerSearch.Query().Where(indexersearch.SearchIDEQ(tvPackSearchKey(jobID, job.CreatedAt)),
		indexersearch.IndexerIDEQ(indexerID)).WithIndexer().Only(ctx)
	if ent.IsNotFound(err) {
		return nil, false, errTVPackUnavailable
	}
	if err != nil {
		return nil, false, err
	}
	if !source.ExpiresAt.After(now) {
		return nil, false, errTVPackStale
	}
	idx := slices.IndexFunc(source.Releases, func(r model.Release) bool { return r.ID == releaseID })
	if idx < 0 || source.Releases[idx].TVPack == nil {
		return nil, false, errTVPackUnavailable
	}
	release := source.Releases[idx]
	if err := app.revalidateTVPackOffer(ctx, tx, placement, season, source.Edges.Indexer, release, ""); err != nil {
		return nil, false, err
	}
	row, err := tx.ClaimTVPackGrab(ctx, jobID, job.CreatedAt, requester, release)
	if err != nil {
		return nil, false, err
	}
	if err := app.captureNZBFastTarget(ctx, tx, row); err != nil {
		return nil, false, err
	}
	return row, true, nil
}

func authorizeTVPackGrab(ctx context.Context, catalog *ent.Client, placementID int64, rootID string) (context.Context, error) {
	placement, err := catalog.TitleSlot.Get(ctx, placementID)
	if ent.IsNotFound(err) {
		return ctx, errTVPackStale
	}
	if err != nil {
		return ctx, err
	}
	if placement.RootFolderID != rootID {
		return ctx, errTVPackStale
	}
	groups, err := identity.RootLibraryGroups(ctx, catalog, []string{rootID})
	if err != nil {
		return ctx, err
	}
	target := access.Target{Kind: access.KindTV, LibraryGroups: groups}
	// The supplied principal may have narrower credential scopes. Also load
	// the actual user and assignments inside the writer transaction.
	if err := authorizeTarget(ctx, tvGrabPermission, target); err != nil {
		return ctx, err
	}
	return currentTVPackPrincipal(ctx, catalog, requestPrincipal(ctx).UserID, target)
}

func currentTVPackPrincipal(ctx context.Context, catalog *ent.Client, requester string, target access.Target) (context.Context, error) {
	current, err := reloadTVPackPrincipal(ctx, catalog, requester)
	if err != nil {
		return ctx, err
	}
	return current, authorizeTarget(current, tvGrabPermission, target)
}

// tvPackAuthority is the authority a pack's workers act under: its
// requester's current grant for an interactive grab, or the server's own TV
// grab transaction for an automatic one, which has no principal (EVL-093).
func tvPackAuthority(ctx context.Context, catalog *ent.Client, pack *ent.TVPackDownload, target access.Target) (context.Context, error) {
	if pack.RequesterID == nil {
		return withAutomaticTVEvaluation(ctx), nil
	}
	return currentTVPackPrincipal(ctx, catalog, *pack.RequesterID, target)
}

func reloadTVPackPrincipal(ctx context.Context, catalog *ent.Client, requester string) (context.Context, error) {
	user, err := catalog.User.Get(ctx, requester)
	if ent.IsNotFound(err) || err == nil && user.Disabled {
		return ctx, errTVPackUnavailable
	}
	if err != nil {
		return ctx, err
	}
	rows, err := identity.LoadAssignments(ctx, catalog, user.ID)
	if err != nil {
		return ctx, err
	}
	assignments, grants := access.ScopedAssignments(user, rows)
	return httpapi.WithPrincipal(ctx, access.Principal{UserID: user.ID, Grants: grants, Assignments: assignments}), nil
}

func (app *App) revalidateTVPackOffer(ctx context.Context, tx *store.Tx, placement, season int64, row *ent.Indexer, release model.Release, ownGrabID string) error {
	if !tvPackIndexerEnabled(ctx, row) || release.Protocol != model.ProtocolUsenet || release.TVPack == nil ||
		managed.ManagedResultIndexer(release.ID) != row.ID {
		return errTVPackStale
	}
	link, err := safeTVNZBURL(row, release.NZBURL)
	if err != nil || link != release.NZBURL {
		return errTVPackStale
	}
	snapshot, err := readTVSeasonEvaluation(ctx, app.releaseParser, tx.Catalog, placement, season, app.clock(), ownGrabID)
	if err != nil {
		var refusal *httpapi.Problem
		if errors.As(err, &refusal) && refusal.Status != 403 {
			return fmt.Errorf("%w: %w", errTVPackStale, err)
		}
		return err
	}
	offer := snapshot.offer
	if err := tx.ValidateTVMonitoringBindings(ctx, store.TVMonitoringInput{RootFolderID: offer.RootID,
		SlotDefinitionID: offer.SlotDefinitionID, QualityProfileID: offer.QualityProfileID, Path: offer.Path}); err != nil {
		return err
	}
	root, err := tx.Catalog.RootFolder.Get(ctx, offer.RootID)
	if err != nil {
		return err
	}
	issue, free := inspectRoot(root)
	if issue != "" {
		return errTVPackStale
	}
	snapshot.target.FreeSpace = []evaluate.Space{{Location: "library", Available: free}}
	if ownGrabID != "" {
		snapshot.target.MinimumFreeBytes, err = downloads.MinimumFreeBytes(ctx, tx.Catalog)
		if err != nil {
			return err
		}
	}
	decision := snapshot.evaluate(ctx, row, acquisition.Release{
		Key: strings.TrimPrefix(release.ID, "managed:"+row.ID+":"), Title: release.Title, Size: release.SizeBytes,
		Protocol: release.Protocol, Download: link, Priority: row.Priority, PublishedAt: release.TVPack.PublishedAt,
		Attributes: map[string]string{"seeders": release.TVPack.Seeders, "peers": release.TVPack.Peers},
	})
	current := snapshot.packOffer(decision)
	if decision.ReleaseID != release.ID || current == nil || !sameTVPackOffer(*release.TVPack, *current) {
		return errTVPackStale
	}
	return nil
}

// tvPackIndexerEnabled reports whether a pack's Newznab indexer may still
// serve it. An automatic pack came from the server's own search, an
// interactive one from a user's season search: each needs its indexer's
// matching use.
func tvPackIndexerEnabled(ctx context.Context, row *ent.Indexer) bool {
	return row != nil && row.Driver == indexer.DriverNewznab && (row.EnableInteractiveSearch ||
		automaticTVEvaluation(ctx) && (row.EnableAutoSearch || row.EnableRss || row.EnableIrc))
}

func sameTVPackOffer(old, current model.TVPackOffer) bool {
	return old.TitleSlotID == current.TitleSlotID && old.SeasonID == current.SeasonID &&
		old.SeasonNumber == current.SeasonNumber && old.TVDBID == current.TVDBID &&
		old.RootID == current.RootID && old.RootPath == current.RootPath && old.Path == current.Path && old.SlotDefinitionID == current.SlotDefinitionID &&
		old.QualityProfileID == current.QualityProfileID && old.FullSeason == current.FullSeason &&
		slices.Equal(old.Targets, current.Targets)
}
