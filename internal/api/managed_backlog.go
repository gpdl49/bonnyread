package api

import (
	"encoding/json"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"context"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/backlog"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
)

func BacklogRuleResource(row *ent.BacklogRule) gen.BacklogRule {
	if row == nil {
		return gen.BacklogRule{}
	}
	body := gen.BacklogRule{Id: row.ID, Name: row.Name, Enabled: row.Enabled, Reasons: row.Reasons, Selector: string(row.Selector),
		Batch: row.Batch, IntervalSeconds: row.IntervalS, MinCycleSeconds: row.MinCycleS, PostReleaseGraceSeconds: row.PostReleaseGraceS,
		ActiveDownloadCap: row.ActiveDownloadCap, Cycle: row.Cycle, CycleStartedAt: row.CycleStartedAt, LastRunAt: row.LastRunAt,
		Version: int(row.Version), Slot: row.SlotDefinitionID}
	if body.Reasons == nil {
		body.Reasons = []string{}
	}
	if row.MediaKind != nil {
		kind := string(*row.MediaKind)
		body.MediaKind = &kind
	}
	if row.Filter != nil {
		if raw, err := json.Marshal(row.Filter); err == nil {
			var filter gen.BacklogFilterNode
			if json.Unmarshal(raw, &filter) == nil {
				body.Filter = &filter
			}
		}
	}
	return body
}
func SearchQueuePage(ctx context.Context, service *managed.Service, params gen.ListSearchQueueParams) (gen.SearchIntentPage, error) {
	const scope = "search-queue\x00"
	limit := valueOr(params.Limit, 50)
	key := scope + string(valueOr(params.State, "")) + "\x00"
	before, err := wantedCursor(valueOr(params.Cursor, ""), key)
	if err != nil {
		return gen.SearchIntentPage{}, err
	}
	var state *searchintent.State
	if params.State != nil {
		value := searchintent.State(*params.State)
		state = &value
	}
	rows, err := service.ListSearchQueue(ctx, state, before, limit)
	if err != nil {
		return gen.SearchIntentPage{}, err
	}
	page := gen.SearchIntentPage{Items: []gen.SearchIntent{}, NextCursor: nullable.NewNullNullable[string]()}
	if len(rows) > limit {
		rows = rows[:limit]
		page.NextCursor = nullable.NewNullableWithValue(base64.RawURLEncoding.EncodeToString(
			[]byte(key + strconv.FormatInt(rows[len(rows)-1].ID, 10))))
	}
	for _, row := range rows {
		item := gen.SearchIntent{Id: strconv.FormatInt(row.ID, 10), ItemId: strconv.FormatInt(row.ItemID, 10),
			Slot: row.SlotDefinitionID, Lane: gen.SearchIntentLane(row.Lane), State: string(row.State), Reason: row.Reason,
			RuleId: row.RuleID, NotBefore: row.NotBefore, SearchId: row.SearchID, CreatedAt: row.CreatedAt,
			DispatchedAt: row.DispatchedAt, FinishedAt: row.FinishedAt}
		if o := row.Outcome; o != nil {
			item.Outcome = &struct {
				Grabbed *[]string `json:"grabbed,omitempty"`
				Reason  *string   `json:"reason,omitempty"`
				Result  string    `json:"result"`
			}{Result: o.Result}
			if o.Reason != "" {
				item.Outcome.Reason = &o.Reason
			}
			if len(o.Grabbed) > 0 {
				item.Outcome.Grabbed = &o.Grabbed
			}
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}
func wantedCursor(cursor, key string) (int64, error) {
	if cursor == "" {
		return 0, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	value, found := strings.CutPrefix(string(raw), key)
	id, parseErr := strconv.ParseInt(value, 10, 64)
	if err != nil || !found || parseErr != nil || id <= 0 {
		return 0, &Problem{Status: http.StatusBadRequest, Code: "cursor_mismatch", Detail: "Cursor does not match this list."}
	}
	return id, nil
}
func ManagedBacklogInput(in gen.BacklogRuleInput) (managed.BacklogRuleInput, error) {
	out := managed.BacklogRuleInput{
		Name: in.Name, Enabled: in.Enabled, Batch: in.Batch, IntervalSeconds: in.IntervalSeconds, MinCycleSeconds: in.MinCycleSeconds,
		PostReleaseGraceSeconds: in.PostReleaseGraceSeconds, ActiveDownloadCap: in.ActiveDownloadCap, Slot: in.Slot,
	}
	if in.Reasons != nil {
		reasons := make([]string, 0, len(*in.Reasons))
		for _, reason := range *in.Reasons {
			reasons = append(reasons, string(reason))
		}
		out.Reasons = &reasons
	}
	if in.Selector != nil {
		value := string(*in.Selector)
		out.Selector = &value
	}
	if in.MediaKind != nil {
		value := string(*in.MediaKind)
		out.MediaKind = &value
	}
	if in.Filter != nil {
		raw, err := json.Marshal(in.Filter)
		if err != nil {
			return out, err
		}
		out.Filter = raw
	}
	return out, nil
}

func ManagedBacklogProblem(err error) error {
	var field *backlog.FieldError
	if errors.As(err, &field) {
		return &Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_filter", Detail: err.Error(),
			Errors: []FieldError{{Code: "invalid_filter", Message: field.Detail, Pointer: field.Path}}}
	}
	return ManagedProblem(err)
}
