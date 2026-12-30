package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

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
)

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
	var afterID string
	if call.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(call.Cursor)
		after, found := strings.CutPrefix(string(raw), scope)
		marker, parseErr := uuid.Parse(after)
		if err != nil || !found || parseErr != nil || marker.String() != after {
			return httpapi.Reply{}, problem(http.StatusBadRequest, "cursor_mismatch", "Cursor does not match this list.")
		}
		afterID = after
	}
	rows, err := tv.ReadDownloads(ctx, app.store.Catalog, afterID, limit)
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
		slot := tv.TargetSlot(row)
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
