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
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersearch"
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
	if !EligibleSearch(slot, s.clock()) {
		return nil, problem(http.StatusConflict, "conflict", "This TV episode has no eligible acquisition slot.")
	}
	if err := s.revalidateTVGrab(ctx, tx.Catalog, slot, candidate, indexerID); err != nil {
		return nil, err
	}
	attached, err := tvcatalog.AttachTVGrab(ctx, tx, slot.ID, candidate.ID)
	if err != nil {
		return nil, GrabClaimProblem(err)
	}
	if attached != nil {
		// The slot joins a Download that is already fetching the release
		// (EVL-091); its submit job is the grab's job.
		if err := s.tvTargetAttached(ctx, tx, attached, slot.ID, owner); err != nil {
			return nil, err
		}
		return s.activeTVSubmitJob(ctx, tx, attached.ID)
	}
	var row *ent.Download
	var created bool
	var torrentTarget string
	if candidate.Protocol == model.ProtocolTorrent {
		// Client selection (DLD-023) routes a TV torrent like a movie one.
		var claim tvcatalog.TVTorrentClaim
		if claim, err = s.TorrentClaim(ctx, tx.Catalog, candidate); err != nil {
			return nil, err
		}
		torrentTarget = claim.Target
		row, created, err = tvcatalog.ClaimTVTorrentGrab(ctx, tx, slot.ID, candidate, claim)
	} else {
		row, created, err = tvcatalog.ClaimTVGrab(ctx, tx, slot.ID, candidate)
	}
	if err != nil {
		return nil, GrabClaimProblem(err)
	}
	if !created {
		// Never enqueue another submission for an active download. The first
		// job may already have completed while observation is still running.
		return s.activeTVSubmitJob(ctx, tx, row.ID)
	}
	if candidate.Protocol != model.ProtocolTorrent {
		if err := s.captureNZBFastTarget(ctx, tx, row); err != nil {
			return nil, err
		}
	}
	if err := s.publishDownload(ctx, tx, row, "created"); err != nil {
		return nil, err
	}
	job, err := s.enqueue(ctx, tx, workflow.Args{Action: workflow.TVSubmitAction, Target: row.ID, Owner: s.owner(), Requester: owner,
		TorrentTarget: torrentTarget, UsenetTarget: row.UsenetTarget}, 0)
	if err != nil {
		return nil, err
	}
	if err := s.notifyDownload(ctx, tx, contract.Grabbed, row, slot, owner, nil); err != nil {
		return nil, err
	}
	return job, nil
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
	usenet := stored.Edges.Indexer != nil && stored.Edges.Indexer.Driver == indexer.DriverNewznab && result.Protocol == model.ProtocolUsenet
	if !torrent && !usenet {
		return empty, "", problem(http.StatusConflict, "protocol_unsupported", "TV grab requires a managed Newznab or torrent indexer release.")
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
	clients, err := torrenttransport.SelectClients(ctx, catalog, model.ProtocolTorrent, dlclient.Routing{})
	if err != nil {
		return tvcatalog.TVTorrentClaim{}, err
	}
	if len(clients) == 0 {
		return tvcatalog.TVTorrentClaim{}, s.refusals.TorrentNotConfigured
	}
	if clients[0].Settings.Mode == torrentclient.Mode(torrenttransport.BlackholeMode) {
		return tvcatalog.TVTorrentClaim{}, problem(http.StatusConflict, "protocol_unsupported", "The torrent blackhole accepts movie grabs only.")
	}
	return tvcatalog.TVTorrentClaim{Target: clients[0].Target, Obligation: downloads.CaptureSeedObligation(candidate.Seed, clients[0].Settings)}, nil
}

func (s *Search) revalidateTVGrab(ctx context.Context, catalog *ent.Client, slot *ent.ItemSlot, candidate model.Release, indexerID string) error {
	placement := slot.Edges.TitleSlot
	series, err := SeriesRecord(ctx, catalog, valueOf(placement.Edges.Title.EntityID))
	if err != nil {
		return err
	}
	// Revalidate the exact current identity: a refresh may have changed the
	// numbers or the air date since the search, or added an episode that now
	// shares the air date.
	if err := checkDailyIdentity(ctx, catalog, slot); errors.Is(err, ErrDailyAmbiguous) {
		return tvDailyAmbiguousProblem()
	} else if err != nil {
		return err
	}
	eval, err := loadEpisodeEvaluation(ctx, s.engine, catalog, slot, episodeCriteria(slot, series.Edges.Entity.Title, 0))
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
	checked := eval.searchVerdict(ctx, candidate.ID, indexerID, acquisition.Release{
		Title: candidate.Title, Size: candidate.SizeBytes, Protocol: candidate.Protocol, Download: candidate.NZBURL,
	})
	switch {
	case checked.Accepted:
		return nil
	case evaluation.HasFailedFinding(checked, evaluate.Blocklisted):
		return s.refusals.ReleaseBlocked
	case evaluation.HasFailedFinding(checked, evaluate.FreeSpace):
		return problem(http.StatusUnprocessableEntity, "minimum_free_space", "There is insufficient free space for this release.")
	default:
		return problem(http.StatusUnprocessableEntity, "release_rejected", "The current TV episode and profile rejected this release.")
	}
}

func GrabClaimProblem(err error) error {
	switch {
	case errors.Is(err, store.ErrTVSlotBusy):
		return problem(http.StatusConflict, "conflict", "Another download is active for this TV episode.")
	case errors.Is(err, store.ErrTVReleaseUsed), errors.Is(err, store.ErrTVDownloadRestored):
		return problem(http.StatusConflict, "conflict", "This release is already tracked by a TV download.")
	case errors.Is(err, store.ErrTVSlotNotEligible), errors.Is(err, store.ErrTVMonitoringRootUnavailable),
		errors.Is(err, store.ErrTVMonitoringSlotUnavailable), errors.Is(err, store.ErrTVMonitoringProfileUnavailable),
		errors.Is(err, store.ErrTVMonitoringPathInvalid), errors.Is(err, store.ErrTVRootKindMismatch), errors.Is(err, store.ErrTVRootSlotMismatch):
		return problem(http.StatusConflict, "conflict", "This TV episode has no eligible acquisition slot.")
	case errors.Is(err, store.ErrTVReleaseInvalid):
		return problem(http.StatusUnprocessableEntity, "release_rejected", "The stored release is unavailable for TV acquisition.")
	default:
		return err
	}
}
