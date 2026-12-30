package app

import (
	"context"
	"encoding/base64"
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
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// authorizeTVDownloadJob requires the slot's grab permission. An import job can
// also be read with the permission that retries it, and so can the Clean job
// that releases its source.
func authorizeTVDownloadJob(ctx context.Context, catalog *ent.Client, args workArgs) error {
	row, err := catalog.Download.Query().Where(download.IDEQ(args.Target), store.TargetsItemKind(item.KindEpisode)).Select(download.FieldID).
		WithTargets(withTVTargetSlot(func(slot *ent.ItemSlotQuery) { slot.WithTitleSlot() })).Only(ctx)
	if err != nil {
		return notFound(err, "Job not found")
	}
	slot := tvTargetSlot(row)
	if (args.Action == tvImportAction || args.Action == tvReleaseSourceAction || args.Action == tvWriteMetadataAction) && authorizeTVAcquisitionSlot(ctx, catalog, tvImportPermission, slot) == nil {
		return nil
	}
	return authorizeTVAcquisitionSlot(ctx, catalog, tvGrabPermission, slot)
}

// withTVTargetSlot loads a TV download's one target with its ItemSlot.
func withTVTargetSlot(slot func(*ent.ItemSlotQuery)) func(*ent.DownloadTargetQuery) {
	return func(target *ent.DownloadTargetQuery) { target.WithItemSlot(slot) }
}

// tvTargetSlot is the ItemSlot of a TV download loaded with withTVTargetSlot.
// A TV episode download has exactly one target.
func tvTargetSlot(row *ent.Download) *ent.ItemSlot { return row.Edges.Targets[0].Edges.ItemSlot }

func (app *App) listTVDownloads(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	result := gen.TVDownloads{Items: []gen.TVDownload{}, NextCursor: nullable.NewNullNullable[string]()}
	if !access.ScopeFilter(requestPrincipal(ctx), "activity:read").Contains(access.Target{Kind: access.KindTV}) {
		return response(http.StatusOK, result)
	}
	limit := call.Limit
	if limit < 1 || limit > 500 {
		limit = 50
	}
	const scope = "tv-downloads\x00"
	// One row per episode download: season packs are listed by
	// listTVPackReservations (D30).
	query := app.store.Catalog.Download.Query().Where(store.TargetsItemKind(item.KindEpisode), store.NotTVPack()).Order(download.ByID()).Limit(limit + 1)
	if call.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(call.Cursor)
		after, found := strings.CutPrefix(string(raw), scope)
		marker, parseErr := uuid.Parse(after)
		if err != nil || !found || parseErr != nil || marker.String() != after {
			return httpapi.Reply{}, problem(http.StatusBadRequest, "cursor_mismatch", "Cursor does not match this list.")
		}
		query.Where(download.IDGT(after))
	}
	// Project the public activity fields. The row's credentials, provenance
	// and import journal stay private to the worker.
	rows, err := query.Select(download.FieldID, download.FieldReleaseTitle, download.FieldPhase, download.FieldDetail,
		download.FieldVersion, download.FieldClientID, download.FieldHeldClientID).
		WithTargets(withTVTargetSlot(func(slot *ent.ItemSlotQuery) {
			slot.Select(itemslot.FieldItemID, itemslot.FieldTitleSlotID).
				WithTitleSlot(func(placement *ent.TitleSlotQuery) {
					placement.Select(titleslot.FieldTitleID).WithTitle(func(series *ent.TitleQuery) {
						series.Select(title.FieldEntityID)
					})
				})
		})).All(ctx)
	if err != nil {
		return httpapi.Reply{}, err
	}
	if len(rows) > limit {
		cursor := base64.RawURLEncoding.EncodeToString([]byte(scope + rows[limit-1].ID))
		result.NextCursor = nullable.NewNullableWithValue(cursor)
		rows = rows[:limit]
	}
	for _, row := range rows {
		id, err := uuid.Parse(row.ID)
		if err != nil {
			return httpapi.Reply{}, err
		}
		slot := tvTargetSlot(row)
		series := slot.Edges.TitleSlot.Edges.Title
		download := gen.TVDownload{Id: id, SeriesId: strconv.FormatInt(valueOf(series.EntityID), 10),
			EpisodeId: strconv.FormatInt(slot.ItemID, 10), ReleaseTitle: row.ReleaseTitle,
			Phase: gen.TVDownloadPhase(row.Phase), Detail: row.Detail, Version: row.Version}
		if row.ClientID != "" {
			download.ClientId = &row.ClientID
		}
		if row.HeldClientID != "" {
			download.HeldClientId = &row.HeldClientID
		}
		result.Items = append(result.Items, download)
	}
	return response(http.StatusOK, result)
}
