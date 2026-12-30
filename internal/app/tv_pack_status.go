package app

import (
	"context"
	"net/http"
	"strconv"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
)

// R8d binds the reservation list and cursor to its HTTP representation.
func (app *App) listTVPackReservations(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	page, err := tv.ListPackReservations(ctx, app.store, requestPrincipal(ctx), call.Cursor, call.Limit)
	if err != nil {
		return httpapi.Reply{}, tvProblem(err)
	}
	result := gen.TVPackReservationPage{
		Items:      make([]gen.TVPackReservation, 0, len(page.Items)),
		NextCursor: nullable.NewNullNullable[string](),
	}
	if page.NextCursor != "" {
		result.NextCursor = nullable.NewNullableWithValue(page.NextCursor)
	}
	for _, reservation := range page.Items {
		result.Items = append(result.Items, tvPackReservationBody(reservation))
	}
	return response(http.StatusOK, result)
}

func tvPackReservationBody(row tv.PackReservation) gen.TVPackReservation {
	body := gen.TVPackReservation{
		Id: row.ID, CreatedAt: row.CreatedAt, TitleSlotId: strconv.FormatInt(row.TitleSlotID, 10),
		SeasonId: strconv.FormatInt(row.SeasonID, 10), RootFolderId: row.RootFolderID,
		FullSeason: row.FullSeason, Phase: gen.TVPackReservationPhase(row.Phase), Version: row.Version,
		HeldClaims: make([]gen.TVPackHeldClaim, 0, len(row.HeldClaims)),
	}
	for _, claim := range row.HeldClaims {
		body.HeldClaims = append(body.HeldClaims, gen.TVPackHeldClaim{
			ItemSlotId: strconv.FormatInt(claim.ItemSlotID, 10), Episode: claim.Episode, Gain: claim.Gain,
		})
	}
	if row.RecoveryReason != "" {
		reason := gen.TVPackRecoveryReason(row.RecoveryReason)
		body.RecoveryReason = &reason
	}
	if row.CoveredEpisodes != nil {
		body.CoveredEpisodes = &row.CoveredEpisodes
	}
	return body
}
