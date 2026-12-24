package app

import (
	"context"
	"database/sql"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvpackgrab"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvpackgrabtarget"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvpackplacement"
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
	if !httpapi.ScopeFilter(principal, "activity:read").Contains(httpapi.Target{Kind: httpapi.KindTV}) {
		return response(http.StatusOK, result)
	}
	all, groups := httpapi.ScopeFilter(principal, "library:read").LibraryGroups(httpapi.KindTV)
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
	query := catalog.TVPackGrab.Query().Order(tvpackgrab.ByID()).Limit(limit + 1)
	if !all {
		roots, err := groupRootFolders(ctx, catalog, groups)
		if err != nil {
			return httpapi.Reply{}, err
		}
		query.Where(tvpackgrab.RootFolderIDIn(roots...))
	}
	if after != "" {
		query.Where(tvpackgrab.IDGT(after))
	}
	rows, err := query.Select(
		tvpackgrab.FieldID, tvpackgrab.FieldCreatedAt, tvpackgrab.FieldTitleSlotID, tvpackgrab.FieldSeasonID,
		tvpackgrab.FieldRootFolderID, tvpackgrab.FieldFullSeason, tvpackgrab.FieldPhase, tvpackgrab.FieldVersion,
		tvpackgrab.FieldNzbURL, tvpackgrab.FieldPlacementPath, tvpackgrab.FieldOfferSnapshot,
		tvpackgrab.FieldAddIntent, tvpackgrab.FieldClientID, tvpackgrab.FieldHeldClientID, tvpackgrab.FieldDetail,
	).WithTargets(func(q *ent.TVPackGrabTargetQuery) {
		q.Select(tvpackgrabtarget.FieldEpisode, tvpackgrabtarget.FieldItemSlotID, tvpackgrabtarget.FieldGain).
			Order(tvpackgrabtarget.ByEpisode())
	}).WithTitleSlot(func(q *ent.TitleSlotQuery) {
		q.Select(titleslot.FieldRootFolderID, titleslot.FieldPath)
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
		id, err := uuid.Parse(row.ID)
		if err != nil {
			return httpapi.Reply{}, err
		}
		status := gen.TVPackReservation{
			Id: id, CreatedAt: row.CreatedAt, TitleSlotId: strconv.FormatInt(row.TitleSlotID, 10),
			SeasonId: strconv.FormatInt(row.SeasonID, 10), RootFolderId: row.RootFolderID,
			FullSeason: row.FullSeason, Phase: gen.TVPackReservationPhase(row.Phase), Version: row.Version,
			HeldClaims: make([]gen.TVPackHeldClaim, 0, len(row.Edges.Targets)),
		}
		for _, claim := range row.Edges.Targets {
			status.HeldClaims = append(status.HeldClaims, gen.TVPackHeldClaim{
				ItemSlotId: strconv.FormatInt(claim.ItemSlotID, 10), Episode: claim.Episode, Gain: claim.Gain,
			})
		}
		if reason := tvPackRecoveryReason(row, journal[row.ID]); reason != "" {
			status.RecoveryReason = &reason
		}
		result.Items = append(result.Items, status)
	}
	return response(http.StatusOK, result)
}

type tvPackImportProgress struct {
	planned, recorded, cleaned int
}

func tvPackJournalProgress(ctx context.Context, catalog *ent.Client, rows []*ent.TVPackGrab) (map[string]tvPackImportProgress, error) {
	var ready []string
	for _, row := range rows {
		if row.Phase == tvpackgrab.PhasePayloadReady {
			ready = append(ready, row.ID)
		}
	}
	if len(ready) == 0 {
		return nil, nil
	}
	ops, err := catalog.TVPackPlacement.Query().Where(tvpackplacement.GrabIDIn(ready...)).
		Select(tvpackplacement.FieldGrabID, tvpackplacement.FieldFileID, tvpackplacement.FieldCleaned).All(ctx)
	if err != nil {
		return nil, err
	}
	progress := make(map[string]tvPackImportProgress, len(ready))
	for _, op := range ops {
		p := progress[op.GrabID]
		p.planned++
		if op.FileID != nil {
			p.recorded++
			if op.Cleaned {
				p.cleaned++
			}
		}
		progress[op.GrabID] = p
	}
	return progress, nil
}

func tvPackRecoveryReason(row *ent.TVPackGrab, progress tvPackImportProgress) gen.TVPackRecoveryReason {
	switch {
	case row.Phase == tvpackgrab.PhaseImported:
		return ""
	case row.NzbURL == "":
		return "release_url_unavailable"
	case row.Edges.TitleSlot == nil || row.Edges.TitleSlot.RootFolderID != row.RootFolderID || row.Edges.TitleSlot.Path != row.PlacementPath:
		return "placement_changed"
	case row.OfferSnapshot == nil && (!row.AddIntent || row.Phase == tvpackgrab.PhasePayloadReady):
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
	case tvpackgrab.PhasePrepared:
		return "awaiting_submission"
	case tvpackgrab.PhaseSubmissionUnknown:
		return "submission_unconfirmed"
	case tvpackgrab.PhaseDuplicateHeld:
		return "duplicate_unresolved"
	case tvpackgrab.PhasePayloadBlocked:
		return "payload_requires_review"
	case tvpackgrab.PhaseFailed:
		return "submission_failed"
	case tvpackgrab.PhasePayloadReady:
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
