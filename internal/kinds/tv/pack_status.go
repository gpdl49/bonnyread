package tv

import (
	"context"
	"database/sql"
	"encoding/base64"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"net/http"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackdownload"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackplacement"
)

func (s *Search) ListPackReservations(ctx context.Context, principal access.Principal, cursor string, limit int) (downloads.PackReservationPage, error) {
	db := s.db
	result := downloads.PackReservationPage{Items: []downloads.PackReservation{}}
	const cursorPrefix = "tv-pack-reservations\x00"
	var after string
	if cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		id, found := strings.CutPrefix(string(raw), cursorPrefix)
		marker, parseErr := uuid.Parse(id)
		if err != nil || !found || parseErr != nil || marker.String() != id {
			return downloads.PackReservationPage{}, problem(http.StatusBadRequest, "cursor_mismatch", "Cursor does not match this list.")
		}
		after = id
	}
	if !access.ScopeFilter(principal, "activity:read").Contains(access.Target{Kind: access.KindTV}) {
		return result, nil
	}
	all, groups := access.ScopeFilter(principal, "library:read").LibraryGroups(access.KindTV)
	if !all && len(groups) == 0 {
		return result, nil
	}

	// The reservation phase, held claims and journal must come from the same
	// snapshot. Import completion removes the claims and changes phase together.
	options := sql.TxOptions{ReadOnly: true}
	if db.IsPostgres() {
		options.Isolation = sql.LevelRepeatableRead
	}
	tx, err := db.Catalog.BeginTx(ctx, &options)
	if err != nil {
		return downloads.PackReservationPage{}, err
	}
	defer tx.Rollback()
	catalog := tx.Client()

	if limit < 1 || limit > 500 {
		limit = 50
	}
	// The reservation is a read view of the pack's Download (D30): its
	// phase, version and held claims (the pending targets) come from it.
	query := catalog.Download.Query().Where(download.HasTvPack()).Order(download.ByID()).Limit(limit + 1)
	if !all {
		roots, err := identity.GroupRootFolders(ctx, catalog, groups)
		if err != nil {
			return downloads.PackReservationPage{}, err
		}
		query.Where(download.HasTvPackWith(tvpackdownload.RootFolderIDIn(roots...)))
	}
	if after != "" {
		query.Where(download.IDGT(after))
	}
	rows, err := query.Select(
		download.FieldID, download.FieldCreatedAt, download.FieldPhase, download.FieldVersion, download.FieldNzbURL,
		download.FieldAddIntent, download.FieldClientID, download.FieldHeldClientID, download.FieldDetail,
		download.FieldTorrentTarget, download.FieldSeedObligation, download.FieldRetention, download.FieldRetentionDetail,
		download.FieldPrivate, download.FieldDataDeleted, download.FieldRemoval, download.FieldTorrentObservation,
		download.FieldObservedAt, download.FieldNoProgressSeconds,
	).WithTvPack(func(q *ent.TVPackDownloadQuery) {
		q.WithTitleSlot(func(q *ent.TitleSlotQuery) { q.Select(titleslot.FieldRootFolderID, titleslot.FieldPath) })
	}).WithTargets(func(q *ent.DownloadTargetQuery) {
		q.Select(downloadtarget.FieldDownloadID, downloadtarget.FieldItemSlotID, downloadtarget.FieldOutcome).Order(downloadtarget.ByItemSlotID())
	}).All(ctx)
	if err != nil {
		return downloads.PackReservationPage{}, err
	}
	if len(rows) > limit {
		cursor := base64.RawURLEncoding.EncodeToString([]byte(cursorPrefix + rows[limit-1].ID))
		result.NextCursor = cursor
		rows = rows[:limit]
	}
	journal, err := tvPackJournalProgress(ctx, catalog, rows)
	if err != nil {
		return downloads.PackReservationPage{}, err
	}
	for _, row := range rows {
		status, err := projectPackReservation(row, journal[row.ID])
		if err != nil {
			return downloads.PackReservationPage{}, err
		}
		result.Items = append(result.Items, status)
	}
	return result, nil
}

// tvPackReservationBody is the published reservation view of a pack
// Download read with its TVPackDownload and targets (D30).
func projectPackReservation(row *ent.Download, progress tvPackImportProgress) (downloads.PackReservation, error) {
	id, err := uuid.Parse(row.ID)
	if err != nil {
		return downloads.PackReservation{}, err
	}
	pack := row.Edges.TvPack
	status := downloads.PackReservation{
		ID: id, CreatedAt: valueOf(row.CreatedAt), TitleSlotID: pack.TitleSlotID,
		SeasonID: pack.SeasonID, RootFolderID: pack.RootFolderID,
		FullSeason: pack.FullSeason, Phase: tvPackReservationPhase(row), Version: row.Version,
		HeldClaims: tvPackHeldClaims(row),
	}
	if row.TorrentTarget != "" {
		status.Torrent = downloads.TorrentBody(row, nil)
		episodes := tvPackEpisodes(pack)
		for _, target := range row.Edges.Targets {
			if number := episodes[target.ItemSlotID]; number > 0 {
				status.TargetEpisodes = append(status.TargetEpisodes, number)
			}
		}
		slices.Sort(status.TargetEpisodes)
	}
	if reason := tvPackRecoveryReason(row, progress); reason != "" {
		status.RecoveryReason = reason
	}
	// The episodes the pack contains but does not gain are shown as covered
	// by it; they are neither targets nor claims (D30).
	if offer := pack.OfferSnapshot; offer != nil {
		covered := []int{}
		for _, target := range offer.Targets {
			if !target.Gain {
				covered = append(covered, target.Episode)
			}
		}
		slices.Sort(covered)
		status.CoveredEpisodes = covered
	}
	return status, nil
}

type tvPackImportProgress struct {
	planned, recorded, cleaned int
}

// tvPackReservationPhase maps a pack Download's phase onto the published
// reservation phases (D30). A submitting Download whose add intent is
// committed is unconfirmed until the client answers; abandoned (ignored by
// the user) reads as failed.
func tvPackReservationPhase(row *ent.Download) string {
	switch row.Phase {
	case download.PhaseSubmitting:
		switch {
		case row.AddIntent:
			return string(download.PhaseSubmissionUnknown)
		case row.Detail == "" || row.Detail == "queued":
			return "prepared"
		default:
			return string(download.PhaseSubmitting)
		}
	case download.PhaseExtracting, download.PhaseProcessing:
		return string(download.PhaseDownloading)
	case download.PhaseImporting:
		return "payload_ready"
	case download.PhaseImportBlocked:
		return "payload_blocked"
	case download.PhaseAbandoned:
		return string(download.PhaseFailed)
	default:
		return string(row.Phase)
	}
}

// tvPackHeldClaims lists the pack's pending targets while the Download can
// still feed them (EVL-061), ordered by episode. Every target is a gain
// episode (D30).
func tvPackHeldClaims(row *ent.Download) []downloads.PackHeldClaim {
	claims := []downloads.PackHeldClaim{}
	if downloadrow.DownloadTerminal(row.Phase) {
		return claims
	}
	episodes := tvPackEpisodes(row.Edges.TvPack)
	for _, target := range row.Edges.Targets {
		if target.Outcome != downloadtarget.OutcomePending {
			continue
		}
		claims = append(claims, downloads.PackHeldClaim{
			ItemSlotID: target.ItemSlotID, Episode: episodes[target.ItemSlotID], Gain: true,
		})
	}
	slices.SortFunc(claims, func(a, b downloads.PackHeldClaim) int { return a.Episode - b.Episode })
	return claims
}

// tvPackEpisodes maps each ItemSlot of the pack's offer to its episode.
func tvPackEpisodes(pack *ent.TVPackDownload) map[int64]int {
	episodes := map[int64]int{}
	if pack != nil && pack.OfferSnapshot != nil {
		for _, target := range pack.OfferSnapshot.Targets {
			episodes[target.ItemSlotID] = target.Episode
		}
	}
	return episodes
}

func tvPackJournalProgress(ctx context.Context, catalog *ent.Client, rows []*ent.Download) (map[string]tvPackImportProgress, error) {
	var ready []string
	for _, row := range rows {
		if row.Phase == download.PhaseImporting {
			ready = append(ready, row.ID)
		}
	}
	if len(ready) == 0 {
		return nil, nil
	}
	ops, err := catalog.TVPackPlacement.Query().Where(tvpackplacement.DownloadIDIn(ready...)).
		Select(tvpackplacement.FieldDownloadID, tvpackplacement.FieldFileID, tvpackplacement.FieldCleaned).All(ctx)
	if err != nil {
		return nil, err
	}
	progress := make(map[string]tvPackImportProgress, len(ready))
	for _, op := range ops {
		p := progress[op.DownloadID]
		p.planned++
		if op.FileID != nil {
			p.recorded++
			if op.Cleaned {
				p.cleaned++
			}
		}
		progress[op.DownloadID] = p
	}
	return progress, nil
}

func tvPackRecoveryReason(row *ent.Download, progress tvPackImportProgress) string {
	pack := row.Edges.TvPack
	switch {
	case row.Phase == download.PhaseImported:
		return ""
	case row.NzbURL == "":
		return "release_url_unavailable"
	case pack.Edges.TitleSlot == nil || pack.Edges.TitleSlot.RootFolderID != pack.RootFolderID || pack.Edges.TitleSlot.Path != pack.PlacementPath:
		return "placement_changed"
	case pack.OfferSnapshot == nil && (!row.AddIntent || row.Phase == download.PhaseImporting):
		return "offer_snapshot_unavailable"
	}

	// Historic rows can contain arbitrary detail. Return only exact known
	// worker codes and use the phase when a persisted detail is unfamiliar.
	switch row.Detail {
	case "torrent_error", "missing_files":
		return "native_failed"
	case "torrent_fetch_unavailable":
		return "nzb_fetch_unavailable"
	case "ambiguous_torrent_marker":
		return "ambiguous_marker"
	case "add_intent_persisted", "add_response_unknown", "marker_absent", "client_identity_changed",
		"conflicting_history", "ambiguous_marker", "unexpected_client_observation", "client_observation_unavailable",
		"duplicate_acknowledged", "external_or_unresolved_original", "password_required", "unpack_blocked",
		"move_failed", "incomplete_history", "add_rejected", "native_failed", "submission_revalidation_refused",
		"downloader_settings_unverified", "indexer_settings_changed", "indexer_budget_denied", "nzb_fetch_unavailable",
		"download_space_insufficient", downloads.DetailReleaseUnavailable:
		return row.Detail
	}
	switch row.Phase {
	case download.PhaseSubmitting:
		if row.AddIntent {
			return "submission_unconfirmed"
		}
		return "awaiting_submission"
	case download.PhaseSubmissionUnknown:
		return "submission_unconfirmed"
	case download.PhaseDuplicateHeld:
		return "duplicate_unresolved"
	case download.PhaseImportBlocked:
		return "payload_requires_review"
	case download.PhaseFailed, download.PhaseAbandoned:
		return "submission_failed"
	case download.PhaseImporting:
		switch {
		case !row.AddIntent || row.ClientID == "" || row.ClientID == row.HeldClientID:
			return "payload_identity_unavailable"
		case progress.planned == 0:
			return "awaiting_import"
		case progress.recorded < progress.planned:
			return "import_placement_pending"
		case progress.cleaned < progress.planned:
			return "import_cleanup_pending"
		default:
			return "import_completion_pending"
		}
	default:
		return ""
	}
}

func PackReservationView(ctx context.Context, catalog *ent.Client, row *ent.Download) (downloads.PackReservation, error) {
	progress, err := tvPackJournalProgress(ctx, catalog, []*ent.Download{row})
	if err != nil {
		return downloads.PackReservation{}, err
	}
	return projectPackReservation(row, progress[row.ID])
}
