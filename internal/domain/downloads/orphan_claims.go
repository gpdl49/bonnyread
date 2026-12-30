package downloads

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	dlhousekeeping "github.com/gpdl49/bonnyread/internal/domain/downloads/housekeeping"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
)

type OrphanNZBFast interface {
	OrphanQueue(context.Context) (count int, uptime int64, err error)
	OrphanAbsent(ctx context.Context, marker, knownID string) (bool, error)
}

type ImportVerification interface {
	VerifyImportedSource(context.Context, *ent.Download) error
}

type OrphanClients struct {
	NZBFast                   OrphanNZBFast
	NZBFastTarget             string
	KeepCompleted, KeepFailed bool
	VerifyImport              ImportVerification
}

func (jobs *Jobs) ConfigureOrphanClients(clients OrphanClients) { jobs.orphanClients = clients }

type orphanChecks struct {
	jobs    *Jobs
	torrent *torrenttransport.Connection
}

func (checks orphanChecks) observeNZBFast(ctx context.Context) error {
	count, uptime, err := checks.jobs.orphanClients.NZBFast.OrphanQueue(ctx)
	if err != nil {
		return incomplete("could not verify the NZBFast queue", err)
	}
	if !checks.jobs.observeOrphanQueue(count, uptime, time.Now()) {
		return incomplete("the NZBFast queue changed or has no comparable predecessor", nil)
	}
	return nil
}

func (jobs *Jobs) observeOrphanQueue(count int, uptime int64, now time.Time) bool {
	jobs.orphanQueueMu.Lock()
	defer jobs.orphanQueueMu.Unlock()
	previous := jobs.orphanQueue
	jobs.orphanQueue = orphanQueueSample{count: count, uptime: uptime, at: now}
	// NZBFast reports uptime in whole seconds. The allowance covers
	// truncation and request timing around an otherwise comparable read.
	elapsed := now.Sub(previous.at)
	if previous.at.IsZero() || uptime < previous.uptime ||
		time.Duration(uptime-previous.uptime)*time.Second+2*time.Second < elapsed ||
		dlclient.Collapsed(previous.count, count) {
		return false
	}
	return true
}

type orphanQueueSample struct {
	count  int
	uptime int64
	at     time.Time
}

func (checks orphanChecks) identify(ctx context.Context, path string) (dlhousekeeping.Candidate, error) {
	marker := filepath.Base(path)
	category := filepath.Base(filepath.Dir(path))
	id, err := uuid.Parse(marker)
	if err != nil || id == uuid.Nil || id.String() != marker {
		return dlhousekeeping.Candidate{}, nil
	}
	catalog := checks.jobs.store.Catalog
	row, err := catalog.Download.Get(ctx, marker)
	if err != nil {
		return dlhousekeeping.Candidate{}, ent.MaskNotFound(err)
	}
	matches, err := checks.matchesCategory(ctx, marker, category)
	if err != nil || !matches {
		return dlhousekeeping.Candidate{}, err
	}
	candidate := dlhousekeeping.Candidate{Identified: true}
	if row.TorrentTarget == "" && !checks.ownsUsenet(row) {
		return candidate, nil
	}
	if !checks.released(row) {
		return candidate, nil
	}
	candidate.Since = *row.UpdatedAt // no earlier than the terminal transition
	candidate.Check = func(ctx context.Context) (bool, error) {
		return checks.recheck(ctx, path, row)
	}
	return candidate, nil
}

func (checks orphanChecks) matchesCategory(ctx context.Context, id, category string) (bool, error) {
	kind := item.KindMovie
	if category == downloadCategories[1] {
		kind = item.KindEpisode
	}
	return checks.jobs.store.Catalog.Download.Query().Where(download.IDEQ(id), downloadrow.TargetsItemKind(kind)).Exist(ctx)
}

func (checks orphanChecks) ownsUsenet(row *ent.Download) bool {
	return row.AddIntent && row.ClientID != "" && row.UsenetTarget != "" &&
		row.UsenetTarget == checks.jobs.orphanClients.NZBFastTarget
}

func (checks orphanChecks) released(row *ent.Download) bool {
	if !downloadrow.DownloadTerminal(row.Phase) || row.UpdatedAt == nil || row.ClientID == "" || row.HeldClientID != "" {
		return false
	}
	switch row.Retention {
	case download.RetentionActive, download.RetentionSeeding, download.RetentionStopped:
		return false
	}
	if row.Removal != nil && *row.Removal != download.RemovalRemoveData {
		return false
	}
	if row.Detail == DetailUserIgnored {
		return false
	}
	switch row.RetentionDetail {
	case DetailClientTargetChanged, DetailUserIgnored, RetentionKeptFailure, RetentionKeptOutside, RetentionKeptUnverified, RetentionKeptLinked, retentionKeptCrossSeed, RetentionRemoved:
		return false
	}
	if row.TorrentTarget == "" {
		clients := checks.jobs.orphanClients
		if row.Phase == download.PhaseImported && clients.KeepCompleted || row.Phase == download.PhaseFailed && clients.KeepFailed {
			return false
		}
	}
	return row.DataDeleted || row.Removal != nil && *row.Removal == download.RemovalRemoveData ||
		row.Retention == download.RetentionVanished && row.Phase == download.PhaseAbandoned && row.Detail == "vanished"
}

func (checks orphanChecks) currentTorrent(ctx context.Context) (*torrenttransport.Connection, error) {
	current, err := checks.jobs.connection(ctx)
	if err != nil {
		return nil, incomplete("could not recheck torrent configuration", err)
	}
	if (checks.torrent == nil) != (current == nil) ||
		current != nil && (current.Blackhole != nil || current.Target != checks.torrent.Target) {
		return nil, incomplete("torrent client target changed during cleanup", nil)
	}
	return current, nil
}

func (checks orphanChecks) purgeClaims(ctx context.Context) ([]string, error) {
	if err := checks.observeNZBFast(ctx); err != nil {
		return nil, err
	}
	connection, err := checks.currentTorrent(ctx)
	if err != nil {
		return nil, err
	}
	torrents, err := checks.jobs.orphanTorrents(ctx, connection)
	if err != nil {
		return nil, err
	}
	claims, err := checks.jobs.claimedDownloadPaths(ctx, torrents.paths)
	if err != nil {
		return nil, err
	}
	roots, err := checks.jobs.store.Catalog.RootFolder.Query().All(ctx)
	if err != nil {
		return nil, err
	}
	for _, root := range roots {
		claims = append(claims, root.Path)
	}
	return claims, nil
}

// Recheck the original identity at purge time. A client may have restored a
// removed item after the move. An empty slot can remain after a process stop
// between reserving it and moving the payload.
func (checks orphanChecks) canPurge(ctx context.Context, slot string) (bool, error) {
	entries, err := os.ReadDir(slot)
	if err != nil || len(entries) == 0 {
		return err == nil, err
	}
	if len(entries) != 1 || !entries[0].IsDir() {
		return false, nil
	}
	for _, category := range downloadCategories {
		path := filepath.Join(checks.jobs.downloadDir, category, entries[0].Name())
		candidate, err := checks.identify(ctx, path)
		if err != nil {
			return false, err
		}
		if candidate.Check != nil {
			return candidate.Check(ctx)
		}
	}
	return false, nil
}

func (checks orphanChecks) recheck(ctx context.Context, path string, captured *ent.Download) (bool, error) {
	catalog := checks.jobs.store.Catalog
	unchanged := func() (bool, error) {
		row, err := catalog.Download.Get(ctx, captured.ID)
		if err != nil {
			return false, ent.MaskNotFound(err)
		}
		if !checks.released(row) || row.Version != captured.Version || !row.UpdatedAt.Equal(*captured.UpdatedAt) ||
			row.ClientID != captured.ClientID || row.TorrentTarget != captured.TorrentTarget || row.UsenetTarget != captured.UsenetTarget ||
			row.TorrentTarget == "" && !checks.ownsUsenet(row) {
			return false, nil
		}
		return checks.matchesCategory(ctx, row.ID, filepath.Base(filepath.Dir(path)))
	}
	if ok, err := unchanged(); !ok || err != nil {
		return false, err
	}
	native := checks.jobs.orphanClients.NZBFast
	nativeID := ""
	if captured.TorrentTarget == "" {
		nativeID = captured.ClientID
	} else if checks.torrent == nil || checks.torrent.Target != captured.TorrentTarget {
		return false, nil
	}
	if captured.Phase == download.PhaseImported {
		verify := checks.jobs.orphanClients.VerifyImport
		if verify == nil || verify.VerifyImportedSource(ctx, captured) != nil {
			return false, nil
		}
	}
	if err := checks.observeNZBFast(ctx); err != nil {
		return false, err
	}
	absent, err := native.OrphanAbsent(ctx, captured.ID, nativeID)
	if err != nil {
		return false, incomplete("NZBFast marker lookup could not prove absence", err)
	}
	if !absent {
		return false, nil
	}
	if err := checks.observeNZBFast(ctx); err != nil {
		return false, err
	}
	connection, err := checks.currentTorrent(ctx)
	if err != nil {
		return false, err
	}
	torrents, err := checks.jobs.orphanTorrents(ctx, connection)
	if err != nil {
		return false, err
	}
	for _, item := range torrents.items {
		if item.Marker == captured.ID || captured.TorrentTarget != "" && string(item.Ref) == captured.ClientID {
			return false, nil
		}
	}
	claims, err := checks.jobs.otherOrphanClaims(ctx, captured.ID, torrents.paths)
	if err != nil || dlhousekeeping.PathClaimed(claims, path) {
		return false, err
	}
	roots, err := catalog.RootFolder.Query().All(ctx)
	if err != nil {
		return false, err
	}
	for _, root := range roots {
		if placement.OverlappingRoots(root.Path, path) || dlhousekeeping.PathClaimed([]string{root.Path}, path) {
			return false, nil
		}
	}
	return unchanged()
}
