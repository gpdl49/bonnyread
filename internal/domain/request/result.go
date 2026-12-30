package request

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// requestView is a request with the progress of its fulfilment, which is nil
// unless the request is approved.
type requestView struct {
	row        *ent.Intent
	fulfilment *RequestFulfilment
}

func (v requestView) resource() (UserRequest, error) {
	out, err := requestResource(v.row)
	out.Fulfilment = v.fulfilment
	return out, err
}

// Progress is read from the job and can change independently of the row.
func (app *Service) tag(view requestView) string {
	var reason *model.RequestFulfilmentReason
	if view.fulfilment != nil {
		reason = view.fulfilment.Reason
	}
	return app.wire.Tag(view.row, reason)
}

func (app *Service) requestView(ctx context.Context, tx *store.Tx, row *ent.Intent) (requestView, error) {
	views, err := app.requestViews(ctx, tx, []*ent.Intent{row})
	if err != nil {
		return requestView{}, err
	}
	return views[0], nil
}

func (app *Service) requestViews(ctx context.Context, tx *store.Tx, rows []*ent.Intent) ([]requestView, error) {
	progress, err := app.requestProgressRows(ctx, tx, rows)
	if err != nil {
		return nil, err
	}
	views := make([]requestView, len(rows))
	for i, row := range rows {
		views[i] = requestView{row: row, fulfilment: progress[i]}
	}
	return views, nil
}
