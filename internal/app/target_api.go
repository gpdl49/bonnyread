package app

import (
	"errors"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackdownload"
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
		filters = append(filters, downloadtarget.HasDownloadWith(downloads.TargetQueueDownloads()))
	case gen.DownloadTargetsViewHistory:
		filters = append(filters, downloadtarget.Or(downloadtarget.OutcomeEQ(downloadtarget.OutcomeSuperseded),
			downloadtarget.Not(downloadtarget.HasDownloadWith(downloadrow.DownloadNonTerminal()))))
	default:
		return result, problem(http.StatusBadRequest, "validation_failed", "view must be queue or history.")
	}
	itemID, slotID := "", ""
	if params.ItemId != nil {
		itemID = *params.ItemId
		id, err := strconv.ParseInt(itemID, 10, 64)
		if err != nil {
			return result, problem(http.StatusBadRequest, "validation_failed", "itemId must be an item id.")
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
				download.FieldCreatedAt, download.FieldFailedAt, download.FieldTorrentTarget, download.FieldSeedObligation,
				download.FieldRetention, download.FieldRetentionDetail, download.FieldPrivate, download.FieldDataDeleted,
				download.FieldRemoval, download.FieldTorrentObservation, download.FieldObservedAt, download.FieldNoProgressSeconds).
				WithTvPack(func(pack *ent.TVPackDownloadQuery) { pack.Select(tvpackdownload.FieldID) })
			if view == gen.DownloadTargetsViewHistory {
				downloads.WithTargetHistory(query)
			}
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
	states := map[int64]downloads.TargetState{}
	for _, row := range rows {
		state, ok := states[row.ItemSlotID]
		if !ok {
			if state, err = downloads.LoadTargetState(ctx, app.store.Catalog, row, now); err != nil {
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

func downloadTargetBody(row *ent.DownloadTarget, state downloads.TargetState) (gen.DownloadTargetRow, error) {
	d := row.Edges.Download
	id, err := uuid.Parse(d.ID)
	if err != nil {
		return gen.DownloadTargetRow{}, err
	}
	body := gen.DownloadTargetRow{Id: row.ID, DownloadId: id, Kind: gen.DownloadTargetKindMovie,
		ItemId: strconv.FormatInt(row.ItemID, 10), SlotId: row.SlotDefinitionID, Outcome: gen.DownloadTargetRowOutcome(row.Outcome),
		Reason: row.Reason, Phase: gen.DownloadTargetRowPhase(d.Phase), Detail: downloads.TargetDetail(row), ReleaseTitle: d.ReleaseTitle,
		CreatedAt: d.CreatedAt, FailedAt: d.FailedAt, RecentFailures: state.RecentFailures,
		Redownloadable: downloads.RedownloadRefusal(row, state) == nil}
	if row.Edges.Item != nil && row.Edges.Item.Kind == item.KindEpisode {
		body.Kind = gen.DownloadTargetKindTV
		if slot := row.Edges.ItemSlot; slot != nil && slot.Edges.TitleSlot != nil && slot.Edges.TitleSlot.Edges.Title != nil {
			if series := slot.Edges.TitleSlot.Edges.Title.EntityID; series != nil {
				seriesID := strconv.FormatInt(*series, 10)
				body.SeriesId = &seriesID
			}
		}
	}
	body.TorrentPack, err = httpapi.DownloadTorrentBody(downloads.TorrentPackTargetBody(d))
	return body, err
}

// RedownloadDownloadTarget serves POST /download-targets/{id}/redownload:
// a user's redownload of one (item, slot), queued in the redownload lane
// behind the recurrence guard (DLD-048, DLD-089 step 4, DLD-093).
func (app *App) RedownloadDownloadTarget(ctx context.Context, id int64) (gen.DownloadTargetRedownload, error) {
	var out gen.DownloadTargetRedownload
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		target, err := downloads.RedownloadTarget(ctx, tx, id)
		if err != nil {
			return notFound(err, "Download target not found")
		}
		if err := authorizeRedownload(ctx, tx.Catalog, target); err != nil {
			return err
		}
		out.Queued, err = downloads.QueueRedownload(ctx, tx, target, app.clock(), requestPrincipal(ctx).UserID,
			func(ctx context.Context, tx *store.Tx) error {
				_, err := app.store.Queue.InsertTx(ctx, tx.SQL, managed.SearchQueueDispatchArgs{}, nil)
				return err
			})
		switch {
		case errors.Is(err, downloads.ErrTargetSettled):
			return problem(http.StatusConflict, "not_redownloadable", "Only a failed or abandoned download's unfilled targets can be redownloaded.")
		case errors.Is(err, downloads.ErrTargetInFlight):
			return problem(http.StatusConflict, "not_redownloadable", "Another download is already fetching this item and slot.")
		case errors.Is(err, downloads.ErrTargetRecurrence):
			return problem(http.StatusConflict, "recurrence_guard", "This item and slot failed 3 times in 24 hours. Acknowledge the recurrence before redownloading.")
		default:
			return err
		}

	})
	return out, err
}

// authorizeRedownload requires search permission on the target's movie or
// TV placement; a target outside the caller's scope is not found.
func authorizeRedownload(ctx context.Context, catalog *ent.Client, target *ent.DownloadTarget) error {
	var err error
	if target.Edges.Item != nil && target.Edges.Item.Kind == item.KindEpisode {
		err = tv.AuthorizeAcquisitionSlot(ctx, catalog, redownloadPermission, target.Edges.ItemSlot, authorizeTarget)
	} else {
		var movie *catalogrow.Movie
		if movie, err = catalogrow.MovieByID(ctx, catalog, target.ItemID); err != nil {
			return notFound(err, "Download target not found")
		}
		err = authorizeMovie(ctx, catalog, redownloadPermission, movie)
	}
	return err
}
