package request

import (
	"context"
	"strings"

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

// tag is the version of the whole representation. The progress is read from
// the job, so a change of reason does not touch the row's own version.
func (v requestView) tag() string {
	tag := Tag(v.row)
	if v.fulfilment == nil || v.fulfilment.Reason == nil {
		return tag
	}
	return strings.TrimSuffix(tag, `"`) + "-" + string(*v.fulfilment.Reason) + `"`
}

func (app *Service) requestView(ctx context.Context, tx *store.Tx, row *ent.Intent) (requestView, error) {
	views, err := app.requestViews(ctx, tx, []*ent.Intent{row})
	if err != nil {
		return requestView{}, err
	}
	return views[0], nil
}

func (app *Service) requestViews(ctx context.Context, tx *store.Tx, rows []*ent.Intent) ([]requestView, error) {
	progress, err := app.readProgress(ctx, tx, rows)
	if err != nil {
		return nil, err
	}
	views := make([]requestView, len(rows))
	for i, row := range rows {
		views[i] = requestView{row: row, fulfilment: progress[i]}
	}
	return views, nil
}
