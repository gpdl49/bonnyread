package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"context"

	"encoding/hex"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/library/monitoring"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/torrentclient"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvsearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const GrabPermission = "library:execute:grab"

func (s *Search) GrabRelease(ctx context.Context, tx *store.Tx, search *ent.TVSearch, resultID, owner string) (*rivertype.JobRow, error) {
	candidate, indexerID, err := readTVGrabResult(ctx, tx.Catalog, search, resultID, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	slot := search.Edges.ItemSlot
	if err := downloadrow.LockItemSlots(ctx, tx.Catalog, slot.ID); err != nil {
		return nil, err
	}
	query := tx.Catalog.ItemSlot.Query().Where(itemslot.IDEQ(slot.ID))
	WithSearchSlot(query)
	slot, err = query.Only(ctx)
	if err != nil {
		return nil, err
	}
	if !eligibleEpisodeSearch(slot, s.clock(), true) {
		return nil, problem(http.StatusConflict, "conflict", "This TV episode has no eligible acquisition slot.")
	}
	if err := s.revalidateTVGrab(ctx, tx.Catalog, slot, &candidate, indexerID); err != nil {
		return s.refuseEpisodeGrab(ctx, tx, slot, err)
	}
	if err := monitoring.ClearSearchHold(ctx, tx, slot.ID); err != nil {
		return nil, err
	}
	row, job, _, err := s.reserveEpisodeGrab(ctx, tx, slot.ID, candidate, owner, nil)
	if err != nil {
		return s.refuseEpisodeGrab(ctx, tx, slot, err)
	}
	if _, err := tx.Catalog.PendingGrab.Delete().Where(pendinggrab.TitleSlotIDEQ(slot.TitleSlotID),
		pendinggrab.ItemIDEQ(slot.ItemID), pendinggrab.ReleaseKeyEQ(candidate.ID)).Exec(ctx); err != nil {
		return nil, err
	}
	if job != nil {
		return job, nil
	}
	return s.activeTVSubmitJob(ctx, tx, row.ID)
}

func (s *Search) refuseEpisodeGrab(ctx context.Context, tx *store.Tx, slot *ent.ItemSlot, err error) (*rivertype.JobRow, error) {
	if errors.Is(err, downloads.ErrIncumbentChanged) {
		if info := slot.Edges.Item.Edges.EpisodeInfo; info != nil {
			if scheduleErr := s.ScheduleResolve(ctx, tx, slot.TitleSlotID, info.SeasonID, s.clock()); scheduleErr != nil {
				return nil, scheduleErr
			}
		}
		return nil, workflow.CommitGrabRefusal(GrabClaimProblem(err))
	}
	return nil, GrabClaimProblem(err)
}

// reserveEpisodeGrab commits the reservation and submission job for every
// single-episode grab. A nil job means the release was already reserved.
func (s *Search) reserveEpisodeGrab(ctx context.Context, tx *store.Tx, slotID int64, candidate model.Release,
	requester string, admit func() error) (*ent.Download, *rivertype.JobRow, bool, error) {
	replacement, err := downloads.InspectGrabReplacement(ctx, tx, candidate.ID, slotID)
	if err != nil {
		return nil, nil, false, err
	}
	targetIDs := replacement.TargetIDs()
	attached, err := tvcatalog.AttachTVGrab(ctx, tx, slotID, candidate.ID, targetIDs...)
	if err != nil {
		return nil, nil, false, err
	}
	if attached != nil {
		if err := workflow.CommitReplacement(ctx, tx, replacement, attached, s.db, 0, s.owner, s.enqueue); err != nil {
			return nil, nil, false, err
		}
		err := s.tvTargetAttached(ctx, tx, attached, slotID, requester)
		return attached, nil, true, err
	}
	var claim tvcatalog.TVTorrentClaim
	if candidate.Protocol == model.ProtocolTorrent {
		claim, err = s.TorrentClaim(ctx, tx.Catalog, candidate)
		if err != nil {
			return nil, nil, false, err
		}
	}
	if admit != nil {
		if err := admit(); err != nil {
			return nil, nil, false, err
		}
	}
	var row *ent.Download
	var created bool
	if candidate.Protocol == model.ProtocolTorrent {
		row, created, err = tvcatalog.ClaimTVTorrentGrab(ctx, tx, slotID, candidate, claim, targetIDs...)
		if err != nil {
			return nil, nil, false, err
		}
	} else {
		row, created, err = tvcatalog.ClaimTVGrab(ctx, tx, slotID, candidate, targetIDs...)
		if err != nil {
			return nil, nil, false, err
		}
	}
	if err != nil || !created {
		return row, nil, false, err
	}
	if candidate.Protocol != model.ProtocolTorrent {
		if err := s.captureNZBFastTarget(ctx, tx, row); err != nil {
			return nil, nil, false, err
		}
	}
	if err := workflow.CommitReplacement(ctx, tx, replacement, row, s.db, 0, s.owner, s.enqueue); err != nil {
		return nil, nil, false, err
	}
	if err := PublishDownload(ctx, tx, row, "created"); err != nil {
		return nil, nil, false, err
	}
	job, err := s.enqueue(ctx, tx, workflow.Args{Action: workflow.TVSubmitAction, Target: row.ID, Owner: s.owner(),
		Requester: requester, TorrentTarget: row.TorrentTarget, UsenetTarget: row.UsenetTarget}, 0)
	if err != nil {
		return nil, nil, false, err
	}
	slot, err := tx.Catalog.ItemSlot.Get(ctx, slotID)
	if err != nil {
		return nil, nil, false, err
	}
	return row, job, true, NotifyDownload(ctx, tx, contract.Grabbed, row, slot, requester, nil)
}

// activeTVSubmitJob replies with the submit job of a Download that is
// already tracked.
func (s *Search) activeTVSubmitJob(ctx context.Context, tx *store.Tx, downloadID string) (*rivertype.JobRow, error) {
	jobs, err := s.db.Queue.JobListTx(ctx, tx.SQL, river.NewJobListParams().Kinds((workflow.Args{}).Kind()).First(1).Where(
		`args ->> 'action' = @action AND args ->> 'target' = @target`,
		river.NamedArgs{"action": workflow.TVSubmitAction, "target": downloadID}))
	if err != nil {
		return nil, err
	}
	if len(jobs.Jobs) == 0 {
		return nil, problem(http.StatusConflict, "conflict", "This release is already tracked by a TV download.")
	}
	return jobs.Jobs[0], nil
}

func readTVGrabResult(ctx context.Context, catalog *ent.Client, search *ent.TVSearch, resultID string, now time.Time) (model.Release, string, error) {
	var empty model.Release
	if !search.CreatedAt.Add(managed.IndexerSearchTTL).After(now) {
		return empty, "", problem(http.StatusUnprocessableEntity, "search_expired", "Start a new search before grabbing a release.")
	}
	if search.State != tvsearch.StateSucceeded {
		return empty, "", problem(http.StatusConflict, "conflict", "Search results are unavailable.")
	}
	indexerID := managed.ManagedResultIndexer(resultID)
	key := strings.TrimPrefix(resultID, "managed:"+indexerID+":")
	if _, err := hex.DecodeString(key); indexerID == "" || err != nil {
		return empty, "", problem(http.StatusNotFound, "not_found", "Release not found.")
	}
	stored, err := catalog.IndexerSearch.Query().Where(indexersearch.SearchIDEQ(search.ID), indexersearch.IndexerIDEQ(indexerID)).
		WithIndexer().Only(ctx)
	if err != nil {
		return empty, "", notFound(err, "Release not found.")
	}
	if !stored.ExpiresAt.After(now) {
		return empty, "", problem(http.StatusUnprocessableEntity, "search_expired", "Start a new search before grabbing a release.")
	}
	i := slices.IndexFunc(stored.Releases, func(release model.Release) bool { return release.ID == resultID })
	if i < 0 {
		return empty, "", problem(http.StatusNotFound, "not_found", "Release not found.")
	}
	result := stored.Releases[i]
	torrent := stored.Edges.Indexer != nil && result.Protocol == model.ProtocolTorrent &&
		managed.IndexerProtocol(stored.Edges.Indexer) == model.ProtocolTorrent
	usenet := stored.Edges.Indexer != nil && managed.IndexerProtocol(stored.Edges.Indexer) == model.ProtocolUsenet && result.Protocol == model.ProtocolUsenet
	if !torrent && !usenet {
		return empty, "", problem(http.StatusConflict, "protocol_unsupported", "TV grab requires a managed release matching the indexer protocol.")
	}
	if !result.Accepted {
		return empty, "", problem(http.StatusUnprocessableEntity, "release_rejected", "The search rejected this release.")
	}
	safe := SafeNZBURL
	if torrent {
		safe = SafeTorrentURL
	}
	link, err := safe(stored.Edges.Indexer, result.NZBURL)
	if err != nil {
		return empty, "", err
	}
	result.NZBURL = link
	return result, indexerID, nil
}

// An NZB URL is persisted for the worker, which must independently validate
// the current origin on fetch. The URL contains no indexer credentials.
func SafeNZBURL(row *ent.Indexer, raw string) (string, error) {
	refusal := problem(http.StatusUnprocessableEntity, "invalid_release_url", "This release has no usable NZB URL for the configured indexer.")
	base, baseErr := url.Parse(row.BaseURL)
	link, linkErr := url.Parse(raw)
	if baseErr != nil || linkErr != nil || link.Opaque != "" || link.Hostname() == "" ||
		(link.Scheme != "http" && link.Scheme != "https") || link.Scheme != base.Scheme ||
		!strings.EqualFold(link.Host, base.Host) || link.User != nil || strings.Contains(raw, "#") {
		return "", refusal
	}
	query, err := url.ParseQuery(link.RawQuery)
	if err != nil {
		return "", refusal
	}
	for name := range query {
		switch strings.ToLower(name) {
		case "apikey", "api_key", "access_token", "token", "auth", "authorization", "password", "passkey", "secret":
			return "", refusal
		}
	}
	redact := httpx.Redactor(row.APIKey)
	decoded, err := url.QueryUnescape(raw)
	if err != nil || redact(raw) != raw || redact(decoded) != decoded {
		return "", refusal
	}
	return link.String(), nil
}

// SafeTorrentURL accepts a magnet or a torrent URL without embedded
// credentials. The fetch goes through the indexer's own outbound client,
// which applies its egress rules (ACQ), so the host is not pinned here:
// Cardigann and native indexers often serve downloads from another host.
func SafeTorrentURL(row *ent.Indexer, raw string) (string, error) {
	if qbittorrent.Magnet(raw) {
		return raw, nil
	}
	refusal := problem(http.StatusUnprocessableEntity, "invalid_release_url", "This release has no usable torrent URL for the configured indexer.")
	link, err := url.Parse(raw)
	if err != nil || link.Opaque != "" || link.Hostname() == "" || (link.Scheme != "http" && link.Scheme != "https") ||
		link.User != nil || strings.Contains(raw, "#") {
		return "", refusal
	}
	redact := httpx.Redactor(row.APIKey)
	decoded, err := url.QueryUnescape(raw)
	if row.APIKey != "" && (err != nil || redact(raw) != raw || redact(decoded) != decoded) {
		return "", refusal
	}
	return link.String(), nil
}

// TorrentClaim selects the torrent client for a TV grab and captures the
// seed obligation (DLD-011, DLD-023). The blackhole serves movies only.
func (s *Search) TorrentClaim(ctx context.Context, catalog *ent.Client, candidate model.Release) (tvcatalog.TVTorrentClaim, error) {
	indexer, err := managed.ReleaseIndexer(ctx, catalog, candidate.ID)
	if err != nil {
		return tvcatalog.TVTorrentClaim{}, err
	}
	clients, err := torrenttransport.SelectClients(ctx, catalog, model.ProtocolTorrent, dlclient.Routing{
		Override: acquisition.ClientHint(indexer),
	})
	if err != nil {
		return tvcatalog.TVTorrentClaim{}, err
	}
	if len(clients) == 0 {
		return tvcatalog.TVTorrentClaim{}, s.refusals.TorrentNotConfigured
	}
	if clients[0].Settings.Mode == torrentclient.Mode(torrenttransport.BlackholeMode) {
		return tvcatalog.TVTorrentClaim{}, s.refusals.TorrentNotConfigured
	}
	policy := acquisition.ApplySeedPolicy(indexer, candidate.Seed, candidate.TVPack != nil)
	claim := tvcatalog.TVTorrentClaim{Target: clients[0].Target, Obligation: downloads.CaptureSeedObligation(policy, clients[0].Settings)}
	if policy != nil {
		claim.Private = policy.Private
	}
	return claim, nil
}

func (s *Search) revalidateTVGrab(ctx context.Context, catalog *ent.Client, slot *ent.ItemSlot, candidate *model.Release, indexerID string) error {
	placement := slot.Edges.TitleSlot
	series, err := SeriesRecord(ctx, catalog, valueOf(placement.Edges.Title.EntityID))
	if err != nil {
		return err
	}
	ctx = evaluation.WithCompiledRules(ctx, &s.rules)
	eval, err := loadEpisodeEvaluation(ctx, s.engine, catalog, slot, episodeCriteria(slot, series.Edges.Entity.Title, 0), valueOf(series.Edges.Entity.Year), candidate.ID, s.clock())
	if err != nil {
		return err
	}
	blocklist, err := downloads.LoadBlocklist(ctx, catalog, time.Now())
	if err != nil {
		return err
	}
	eval.target.Blocklisted = blocklist.Lookup
	root, err := catalog.RootFolder.Get(ctx, placement.RootFolderID)
	if err != nil {
		return notFound(err, "TV library root not found.")
	}
	issue, free := s.inspectRoot(root)
	if issue != "" {
		return problem(http.StatusConflict, "conflict", "The configured TV library directory is unavailable.")
	}
	eval.target.FreeSpace = []evaluate.Space{{Location: "library", Available: free}}
	if _, err := eval.dailyTarget(candidate.Title); errors.Is(err, ErrDailyAmbiguous) || errors.Is(err, releaseparser.ErrAmbiguousTVDate) {
		return problem(http.StatusConflict, "conflict", err.Error())
	}
	release, err := evaluation.RestoreRelease(ctx, catalog, *candidate, indexerID)
	if err != nil {
		return err
	}
	checked := eval.searchVerdict(ctx, candidate.ID, indexerID, release)
	switch {
	case checked.Accepted:
		candidate.Metadata = checked.Metadata
		candidate.ProfileGeneration = checked.ProfileGeneration
		return nil
	case evaluation.HasFailedFinding(checked, evaluate.Blocklisted):
		return s.refusals.ReleaseBlocked
	case evaluation.HasFailedFinding(checked, evaluate.FreeSpace):
		return problem(http.StatusUnprocessableEntity, "minimum_free_space", "There is insufficient free space for this release.")
	default:
		if checked.Evaluation != nil && slices.ContainsFunc(checked.Evaluation.Findings, func(f model.EvaluationFinding) bool {
			return f.Stage == string(evaluate.StageIncumbent) && f.Outcome == string(evaluate.Fail)
		}) {
			return downloads.ErrIncumbentChanged
		}
		return problem(http.StatusUnprocessableEntity, "release_rejected", "The current TV episode and profile rejected this release.")
	}
}

func GrabClaimProblem(err error) error {
	switch {
	case errors.Is(err, downloads.ErrPackPartialReplacement), errors.Is(err, downloads.ErrIncumbentChanged):
		return problem(http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, store.ErrTVSlotBusy):
		return problem(http.StatusConflict, "conflict", "Another download is active for this TV episode.")
	case errors.Is(err, store.ErrTVReleaseUsed), errors.Is(err, store.ErrTVDownloadRestored):
		return problem(http.StatusConflict, "conflict", "This release is already tracked by a TV download.")
	case errors.Is(err, store.ErrTVSlotNotEligible), errors.Is(err, model.ErrTVMonitoringRootUnavailable),
		errors.Is(err, model.ErrTVMonitoringSlotUnavailable), errors.Is(err, model.ErrTVMonitoringProfileUnavailable),
		errors.Is(err, model.ErrTVMonitoringPathInvalid), errors.Is(err, store.ErrTVRootKindMismatch), errors.Is(err, store.ErrTVRootSlotMismatch):
		return problem(http.StatusConflict, "conflict", "This TV episode has no eligible acquisition slot.")
	case errors.Is(err, store.ErrTVReleaseInvalid):
		return problem(http.StatusUnprocessableEntity, "release_rejected", "The stored release is unavailable for TV acquisition.")
	default:
		return err
	}
}
