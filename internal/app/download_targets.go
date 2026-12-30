package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchledger"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

const redownloadPermission = "library:execute:search"

// ListDownloadTargets serves GET /download-targets: the queue or history
// per (item, slot) target, so a Download that feeds two slots appears in
// the queue of each (DLD-048). Movie rows follow listDownloads' scope and
// TV rows listTVDownloads'.
func (app *App) ListDownloadTargets(ctx context.Context, params gen.ListDownloadTargetsParams) (gen.DownloadTargetPage, error) {
	result := gen.DownloadTargetPage{Items: []gen.DownloadTargetRow{}, NextCursor: nullable.NewNullNullable[string]()}
	scope := access.ScopeFilter(requestPrincipal(ctx), "activity:read")
	movies, _ := scope.LibraryGroups(access.KindMovie)
	tv := scope.Contains(access.Target{Kind: access.KindTV})
	if !movies && !tv {
		return result, nil
	}
	view := gen.DownloadTargetsViewQueue
	if params.View != nil {
		view = *params.View
	}
	limit := 50
	if params.Limit != nil && *params.Limit >= 1 && *params.Limit <= 500 {
		limit = *params.Limit
	}
	filters := []predicate.DownloadTarget{}
	switch view {
	case gen.DownloadTargetsViewQueue:
		filters = append(filters, downloadtarget.HasDownloadWith(downloadrow.DownloadNonTerminal()))
	case gen.DownloadTargetsViewHistory:
		filters = append(filters, downloadtarget.Not(downloadtarget.HasDownloadWith(downloadrow.DownloadNonTerminal())))
	default:
		return result, problem(http.StatusBadRequest, "invalid_request", "view must be queue or history.")
	}
	itemID, slotID := "", ""
	if params.ItemId != nil {
		itemID = *params.ItemId
		id, err := strconv.ParseInt(itemID, 10, 64)
		if err != nil {
			return result, problem(http.StatusBadRequest, "invalid_request", "itemId must be an item id.")
		}
		filters = append(filters, downloadtarget.ItemIDEQ(id))
	}
	if params.SlotId != nil {
		slotID = *params.SlotId
		filters = append(filters, downloadtarget.SlotDefinitionIDEQ(slotID))
	}
	episode := downloadtarget.HasItemWith(item.KindEQ(item.KindEpisode))
	switch {
	case movies && !tv:
		filters = append(filters, downloadtarget.Not(episode))
	case tv && !movies:
		filters = append(filters, episode)
	}
	// The cursor is bound to the view and filters it was issued for.
	marker := fmt.Sprintf("download-targets\x00%s\x00%s\x00%s\x00", view, itemID, slotID)
	if params.Cursor != nil && *params.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(*params.Cursor)
		after, found := strings.CutPrefix(string(raw), marker)
		id, parseErr := strconv.ParseInt(after, 10, 64)
		if err != nil || !found || parseErr != nil || id < 1 {
			return result, problem(http.StatusBadRequest, "cursor_mismatch", "Cursor does not match this list.")
		}
		filters = append(filters, downloadtarget.IDLT(id))
	}
	rows, err := app.store.Catalog.DownloadTarget.Query().Where(filters...).Order(ent.Desc(downloadtarget.FieldID)).Limit(limit + 1).
		WithDownload(func(query *ent.DownloadQuery) {
			query.Select(download.FieldID, download.FieldReleaseTitle, download.FieldPhase, download.FieldDetail,
				download.FieldCreatedAt, download.FieldFailedAt)
		}).
		WithItem(func(query *ent.ItemQuery) { query.Select(item.FieldKind) }).
		WithItemSlot(func(slot *ent.ItemSlotQuery) {
			slot.Select(itemslot.FieldTitleSlotID).WithTitleSlot(func(placement *ent.TitleSlotQuery) {
				placement.Select(titleslot.FieldTitleID).WithTitle(func(series *ent.TitleQuery) { series.Select(title.FieldEntityID) })
			})
		}).All(ctx)
	if err != nil {
		return result, err
	}
	if len(rows) > limit {
		cursor := base64.RawURLEncoding.EncodeToString([]byte(marker + strconv.FormatInt(rows[limit-1].ID, 10)))
		result.NextCursor = nullable.NewNullableWithValue(cursor)
		rows = rows[:limit]
	}
	now := app.clock()
	states := map[int64]targetState{}
	for _, row := range rows {
		state, ok := states[row.ItemSlotID]
		if !ok {
			if state, err = loadTargetState(ctx, app.store.Catalog, row, now); err != nil {
				return result, err
			}
			states[row.ItemSlotID] = state
		}
		body, err := downloadTargetBody(row, state)
		if err != nil {
			return result, err
		}
		result.Items = append(result.Items, body)
	}
	return result, nil
}

// targetState is what redownload depends on for one (item, slot).
type targetState struct {
	recentFailures int
	inFlight       bool
}

// loadTargetState counts the (item, slot)'s failed Downloads in the
// recurrence window since the user's last acknowledgement (DLD-093; a query
// over Download rows, not a counter) and whether another Download is
// already fetching it.
func loadTargetState(ctx context.Context, client *ent.Client, target *ent.DownloadTarget, now time.Time) (targetState, error) {
	since := now.Add(-redownloadWindow)
	ledger, err := client.SearchLedger.Query().Where(searchledger.ItemIDEQ(target.ItemID),
		searchledger.SlotDefinitionIDEQ(target.SlotDefinitionID)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return targetState{}, err
	}
	if ledger != nil && ledger.RecurrenceAckAt != nil && ledger.RecurrenceAckAt.After(since) {
		since = *ledger.RecurrenceAckAt
	}
	recent, err := client.Download.Query().Where(download.PhaseEQ(download.PhaseFailed), download.FailedAtGT(since),
		download.HasTargetsWith(downloadtarget.ItemIDEQ(target.ItemID), downloadtarget.SlotDefinitionIDEQ(target.SlotDefinitionID))).Count(ctx)
	if err != nil {
		return targetState{}, err
	}
	inFlight, err := client.DownloadTarget.Query().Where(downloadrow.InFlightTargets(target.ItemSlotID)).Exist(ctx)
	return targetState{recentFailures: recent, inFlight: inFlight}, err
}

// redownloadRefusal is why a target cannot be redownloaded now, or nil.
func redownloadRefusal(target *ent.DownloadTarget, state targetState) error {
	phase := target.Edges.Download.Phase
	switch {
	case phase != download.PhaseFailed && phase != download.PhaseAbandoned,
		target.Outcome == downloadtarget.OutcomeImported, target.Outcome == downloadtarget.OutcomeNotWanted:
		return problem(http.StatusConflict, "not_redownloadable", "Only a failed or abandoned download's unfilled targets can be redownloaded.")
	case state.inFlight:
		return problem(http.StatusConflict, "not_redownloadable", "Another download is already fetching this item and slot.")
	case state.recentFailures >= redownloadLimit:
		return problem(http.StatusConflict, "recurrence_guard",
			"This item and slot failed 3 times in 24 hours. Acknowledge the recurrence before redownloading.")
	}
	return nil
}

func downloadTargetBody(row *ent.DownloadTarget, state targetState) (gen.DownloadTargetRow, error) {
	d := row.Edges.Download
	id, err := uuid.Parse(d.ID)
	if err != nil {
		return gen.DownloadTargetRow{}, err
	}
	body := gen.DownloadTargetRow{Id: row.ID, DownloadId: id, Kind: gen.DownloadTargetKindMovie,
		ItemId: strconv.FormatInt(row.ItemID, 10), SlotId: row.SlotDefinitionID, Outcome: gen.DownloadTargetRowOutcome(row.Outcome),
		Reason: row.Reason, Phase: gen.DownloadTargetRowPhase(d.Phase), Detail: d.Detail, ReleaseTitle: d.ReleaseTitle,
		CreatedAt: d.CreatedAt, FailedAt: d.FailedAt, RecentFailures: state.recentFailures,
		Redownloadable: redownloadRefusal(row, state) == nil}
	if row.Edges.Item != nil && row.Edges.Item.Kind == item.KindEpisode {
		body.Kind = gen.DownloadTargetKindTV
		if slot := row.Edges.ItemSlot; slot != nil && slot.Edges.TitleSlot != nil && slot.Edges.TitleSlot.Edges.Title != nil {
			if series := slot.Edges.TitleSlot.Edges.Title.EntityID; series != nil {
				seriesID := strconv.FormatInt(*series, 10)
				body.SeriesId = &seriesID
			}
		}
	}
	return body, nil
}

// RedownloadDownloadTarget serves POST /download-targets/{id}/redownload:
// a user's redownload of one (item, slot), queued in the redownload lane
// behind the recurrence guard (DLD-048, DLD-089 step 4, DLD-093).
func (app *App) RedownloadDownloadTarget(ctx context.Context, id int64) (gen.DownloadTargetRedownload, error) {
	var out gen.DownloadTargetRedownload
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		target, err := tx.Catalog.DownloadTarget.Query().Where(downloadtarget.IDEQ(id)).WithDownload().
			WithItem(func(query *ent.ItemQuery) { query.Select(item.FieldKind) }).
			WithItemSlot(func(slot *ent.ItemSlotQuery) { slot.WithTitleSlot() }).Only(ctx)
		if err != nil {
			return notFound(err, "Download target not found")
		}
		if err := authorizeRedownload(ctx, tx.Catalog, target); err != nil {
			return err
		}
		state, err := loadTargetState(ctx, tx.Catalog, target, app.clock())
		if err != nil {
			return err
		}
		if refusal := redownloadRefusal(target, state); refusal != nil {
			return refusal
		}
		user := requestPrincipal(ctx).UserID
		var createdBy *string
		if user != "" {
			createdBy = &user
		}
		queued, err := managed.EnqueueSearchIntent(ctx, tx, managed.SearchIntentInput{ItemID: target.ItemID, Slot: target.SlotDefinitionID,
			Lane: searchintent.LaneRedownload, Reason: "user_redownload", CreatedBy: createdBy})
		if err != nil {
			return err
		}
		out.Queued = queued
		if !queued {
			return nil
		}
		_, err = app.store.Queue.InsertTx(ctx, tx.SQL, managed.SearchQueueDispatchArgs{}, nil)
		return err
	})
	return out, err
}

// authorizeRedownload requires search permission on the target's movie or
// TV placement; a target outside the caller's scope is not found.
func authorizeRedownload(ctx context.Context, catalog *ent.Client, target *ent.DownloadTarget) error {
	var err error
	if target.Edges.Item != nil && target.Edges.Item.Kind == item.KindEpisode {
		err = authorizeTVAcquisitionSlot(ctx, catalog, redownloadPermission, target.Edges.ItemSlot)
	} else {
		var movie *store.Movie
		if movie, err = store.MovieByID(ctx, catalog, target.ItemID); err != nil {
			return notFound(err, "Download target not found")
		}
		err = authorizeMovie(ctx, catalog, redownloadPermission, movie)
	}
	return err
}
