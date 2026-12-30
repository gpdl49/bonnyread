package app

import (
	"context"
	"database/sql"
	"encoding/base64"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackdownload"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackplacement"
)

func (app *App) listTVPackReservations(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	result := gen.TVPackReservationPage{
		Items: []gen.TVPackReservation{}, NextCursor: nullable.NewNullNullable[string](),
	}
	const cursorPrefix = "tv-pack-reservations\x00"
	var after string
	if call.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(call.Cursor)
		id, found := strings.CutPrefix(string(raw), cursorPrefix)
		marker, parseErr := uuid.Parse(id)
		if err != nil || !found || parseErr != nil || marker.String() != id {
			return httpapi.Reply{}, problem(http.StatusBadRequest, "cursor_mismatch", "Cursor does not match this list.")
		}
		after = id
	}
	principal := requestPrincipal(ctx)
	if !access.ScopeFilter(principal, "activity:read").Contains(access.Target{Kind: access.KindTV}) {
		return response(http.StatusOK, result)
	}
	all, groups := access.ScopeFilter(principal, "library:read").LibraryGroups(access.KindTV)
	if !all && len(groups) == 0 {
		return response(http.StatusOK, result)
	}

	// The reservation phase, held claims and journal must come from the same
	// snapshot. Import completion removes the claims and changes phase together.
	options := sql.TxOptions{ReadOnly: true}
	if app.store.IsPostgres() {
		options.Isolation = sql.LevelRepeatableRead
	}
	tx, err := app.store.Catalog.BeginTx(ctx, &options)
	if err != nil {
		return httpapi.Reply{}, err
	}
	defer tx.Rollback()
	catalog := tx.Client()

	limit := call.Limit
	if limit < 1 || limit > 500 {
		limit = 50
	}
	// The reservation is a read view of the pack's Download (D30): its
	// phase, version and held claims (the pending targets) come from it.
	query := catalog.Download.Query().Where(download.HasTvPack()).Order(download.ByID()).Limit(limit + 1)
	if !all {
		roots, err := identity.GroupRootFolders(ctx, catalog, groups)
		if err != nil {
			return httpapi.Reply{}, err
		}
		query.Where(download.HasTvPackWith(tvpackdownload.RootFolderIDIn(roots...)))
	}
	if after != "" {
		query.Where(download.IDGT(after))
	}
	rows, err := query.Select(
		download.FieldID, download.FieldCreatedAt, download.FieldPhase, download.FieldVersion, download.FieldNzbURL,
		download.FieldAddIntent, download.FieldClientID, download.FieldHeldClientID, download.FieldDetail,
	).WithTvPack(func(q *ent.TVPackDownloadQuery) {
		q.WithTitleSlot(func(q *ent.TitleSlotQuery) { q.Select(titleslot.FieldRootFolderID, titleslot.FieldPath) })
	}).WithTargets(func(q *ent.DownloadTargetQuery) {
		q.Select(downloadtarget.FieldDownloadID, downloadtarget.FieldItemSlotID, downloadtarget.FieldOutcome).Order(downloadtarget.ByItemSlotID())
	}).All(ctx)
	if err != nil {
		return httpapi.Reply{}, err
	}
	if len(rows) > limit {
		cursor := base64.RawURLEncoding.EncodeToString([]byte(cursorPrefix + rows[limit-1].ID))
		result.NextCursor = nullable.NewNullableWithValue(cursor)
		rows = rows[:limit]
	}
	journal, err := tvPackJournalProgress(ctx, catalog, rows)
	if err != nil {
		return httpapi.Reply{}, err
	}
	for _, row := range rows {
		status, err := tvPackReservationBody(row, journal[row.ID])
		if err != nil {
			return httpapi.Reply{}, err
		}
		result.Items = append(result.Items, status)
	}
	return response(http.StatusOK, result)
}

// tvPackReservationBody is the published reservation view of a pack
// Download read with its TVPackDownload and targets (D30).
func tvPackReservationBody(row *ent.Download, progress tvPackImportProgress) (gen.TVPackReservation, error) {
	id, err := uuid.Parse(row.ID)
	if err != nil {
		return gen.TVPackReservation{}, err
	}
	pack := row.Edges.TvPack
	status := gen.TVPackReservation{
		Id: id, CreatedAt: valueOf(row.CreatedAt), TitleSlotId: strconv.FormatInt(pack.TitleSlotID, 10),
		SeasonId: strconv.FormatInt(pack.SeasonID, 10), RootFolderId: pack.RootFolderID,
		FullSeason: pack.FullSeason, Phase: tvPackReservationPhase(row), Version: row.Version,
		HeldClaims: tvPackHeldClaims(row),
	}
	if reason := tvPackRecoveryReason(row, progress); reason != "" {
		status.RecoveryReason = &reason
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
		status.CoveredEpisodes = &covered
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
func tvPackReservationPhase(row *ent.Download) gen.TVPackReservationPhase {
	switch row.Phase {
	case download.PhaseSubmitting:
		switch {
		case row.AddIntent:
			return gen.TVPackReservationPhaseSubmissionUnknown
		case row.Detail == "" || row.Detail == "queued":
			return gen.TVPackReservationPhasePrepared
		default:
			return gen.TVPackReservationPhaseSubmitting
		}
	case download.PhaseExtracting, download.PhaseProcessing:
		return gen.TVPackReservationPhaseDownloading
	case download.PhaseImporting:
		return gen.TVPackReservationPhasePayloadReady
	case download.PhaseImportBlocked:
		return gen.TVPackReservationPhasePayloadBlocked
	case download.PhaseAbandoned:
		return gen.TVPackReservationPhaseFailed
	default:
		return gen.TVPackReservationPhase(row.Phase)
	}
}

// tvPackHeldClaims lists the pack's pending targets while the Download can
// still feed them (EVL-061), ordered by episode. Every target is a gain
// episode (D30).
func tvPackHeldClaims(row *ent.Download) []gen.TVPackHeldClaim {
	claims := []gen.TVPackHeldClaim{}
	if downloadrow.DownloadTerminal(row.Phase) {
		return claims
	}
	episodes := tvPackEpisodes(row.Edges.TvPack)
	for _, target := range row.Edges.Targets {
		if target.Outcome != downloadtarget.OutcomePending {
			continue
		}
		claims = append(claims, gen.TVPackHeldClaim{
			ItemSlotId: strconv.FormatInt(target.ItemSlotID, 10), Episode: episodes[target.ItemSlotID], Gain: true,
		})
	}
	slices.SortFunc(claims, func(a, b gen.TVPackHeldClaim) int { return a.Episode - b.Episode })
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

func tvPackRecoveryReason(row *ent.Download, progress tvPackImportProgress) gen.TVPackRecoveryReason {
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
	case "add_intent_persisted", "add_response_unknown", "marker_absent", "client_identity_changed",
		"conflicting_history", "ambiguous_marker", "unexpected_client_observation", "client_observation_unavailable",
		"duplicate_acknowledged", "external_or_unresolved_original", "password_required", "unpack_blocked",
		"move_failed", "incomplete_history", "add_rejected", "native_failed", "submission_revalidation_refused",
		"downloader_settings_unverified", "indexer_settings_changed", "indexer_budget_denied", "nzb_fetch_unavailable",
		"download_space_insufficient":
		return gen.TVPackRecoveryReason(row.Detail)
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
