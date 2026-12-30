package requestadapter

import (
	"encoding/json"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/domain/request/model"
)

func mapPointer[A, B any](from *A, convert func(A) B) *B {
	if from == nil {
		return nil
	}
	to := convert(*from)
	return &to
}

func mapSlice[A, B any](from []A, convert func(A) B) []B {
	if from == nil {
		return nil
	}
	to := make([]B, len(from))
	for i, value := range from {
		to[i] = convert(value)
	}
	return to
}

func mapNullable[A, B any](from nullable.Nullable[A], convert func(A) B) nullable.Nullable[B] {
	if !from.IsSpecified() {
		return nil
	}
	if from.IsNull() {
		return nullable.NewNullNullable[B]()
	}
	value, _ := from.Get()
	return nullable.NewNullableWithValue(convert(value))
}

func requestTargetJSON(target gen.RequestTarget) json.RawMessage {
	value, _ := target.MarshalJSON()
	return value
}

func wireRequestTarget(value json.RawMessage) gen.RequestTarget {
	var target gen.RequestTarget
	_ = target.UnmarshalJSON(value)
	return target
}

func toCreateUserRequest(v gen.CreateUserRequest) request.CreateUserRequest {
	return request.CreateUserRequest{
		BypassQuota:     v.BypassQuota,
		IncludeSpecials: v.IncludeSpecials,
		Preset:          (*model.RequestPreset)(v.Preset),
		SearchOnFulfil:  v.SearchOnFulfil,
		SlotId:          v.SlotId,
		Target:          requestTargetJSON(v.Target),
	}
}

func toCreateIssue(v gen.CreateIssue) request.CreateIssue {
	return request.CreateIssue{
		EntityId: v.EntityId,
		ItemId:   v.ItemId,
		Kind:     request.IssueKind(v.Kind),
		Message:  v.Message,
		SlotId:   v.SlotId,
		TitleId:  v.TitleId,
	}
}

func toListUserRequestsParams(v gen.ListUserRequestsParams) request.ListUserRequestsParams {
	return request.ListUserRequestsParams{
		Limit:   v.Limit,
		Cursor:  v.Cursor,
		Include: (*request.ListUserRequestsParamsInclude)(v.Include),
	}
}

func toListIssuesParams(v gen.ListIssuesParams) request.ListIssuesParams {
	return request.ListIssuesParams{
		Limit:   v.Limit,
		Cursor:  v.Cursor,
		Status:  (*request.IssueStatus)(v.Status),
		TitleId: v.TitleId,
	}
}

func toSlotRequestRightsSetting(v gen.SlotRequestRightsSetting) request.SlotRequestRightsSetting {
	return request.SlotRequestRightsSetting{
		AutoApproveFor: mapNullable(v.AutoApproveFor, func(roles []gen.SlotRequestRole) []request.SlotRequestRole {
			return mapSlice(roles, func(role gen.SlotRequestRole) request.SlotRequestRole { return request.SlotRequestRole(role) })
		}),
		RequestableBy: mapNullable(v.RequestableBy, func(roles []gen.SlotRequestRole) []request.SlotRequestRole {
			return mapSlice(roles, func(role gen.SlotRequestRole) request.SlotRequestRole { return request.SlotRequestRole(role) })
		}),
	}
}

func fromUserRequest(v request.UserRequest) gen.UserRequest {
	return gen.UserRequest{
		CreatedAt:        v.CreatedAt,
		DecidedAt:        v.DecidedAt,
		DecidedBy:        v.DecidedBy,
		DeclineReason:    v.DeclineReason,
		WithdrawalReason: v.WithdrawalReason,
		FulfilledAt:      v.FulfilledAt,
		Fulfilment:       mapPointer(v.Fulfilment, fromRequestFulfilment),
		Id:               v.Id,
		IgnoreQuota:      v.IgnoreQuota,
		IncludeSpecials:  v.IncludeSpecials,
		MediaKind:        gen.UserRequestMediaKind(v.MediaKind),
		Preset:           (*gen.RequestPreset)(v.Preset),
		QuotaUnits:       v.QuotaUnits,
		RequestedBy:      v.RequestedBy,
		SearchOnFulfil:   v.SearchOnFulfil,
		SlotId:           v.SlotId,
		Status:           gen.UserRequestStatus(v.Status),
		Target:           wireRequestTarget(v.Target),
		WithdrawnAt:      v.WithdrawnAt,
		WithdrawnBy:      v.WithdrawnBy,
	}
}

func fromRequestFulfilment(v request.RequestFulfilment) gen.RequestFulfilment {
	return gen.RequestFulfilment{
		JobId:  v.JobId,
		Reason: (*gen.RequestFulfilmentReason)(v.Reason),
		State:  gen.RequestFulfilmentState(v.State),
	}
}

func fromRequestPage(v request.RequestPage) gen.RequestPage {
	return gen.RequestPage{
		Items:      mapSlice(v.Items, fromUserRequest),
		NextCursor: v.NextCursor,
		TotalCount: v.TotalCount,
	}
}

func fromRequestQuotas(v request.RequestQuotas) gen.RequestQuotas {
	if v == nil {
		return nil
	}
	out := make(gen.RequestQuotas, len(v))
	for kind, quota := range v {
		out[kind] = fromKindQuota(quota)
	}
	return out
}

func fromKindQuota(v request.KindQuota) gen.KindQuota {
	return gen.KindQuota{
		Days:      v.Days,
		Limit:     v.Limit,
		Remaining: v.Remaining,
		ResetsAt:  v.ResetsAt,
		Used:      v.Used,
	}
}

func fromRequestSlotList(v request.RequestSlotList) gen.RequestSlotList {
	return gen.RequestSlotList{
		Items: mapSlice(v.Items, fromRequestSlot),
	}
}

func fromRequestSlot(v request.RequestSlot) gen.RequestSlot {
	return gen.RequestSlot{
		AutoApprove: v.AutoApprove,
		Default:     v.Default,
		Id:          v.Id,
		Name:        v.Name,
	}
}

func fromConfiguredRequestQuota(v request.ConfiguredRequestQuota) gen.ConfiguredRequestQuota {
	return gen.ConfiguredRequestQuota{
		Configured: mapNullable(v.Configured, fromNullableRequestQuotaSetting),
	}
}

func fromNullableRequestQuotaSetting(v request.NullableRequestQuotaSetting) gen.NullableRequestQuotaSetting {
	return gen.NullableRequestQuotaSetting{
		Days:  v.Days,
		Limit: v.Limit,
	}
}

func fromSlotRequestRights(v request.SlotRequestRights) gen.SlotRequestRights {
	return gen.SlotRequestRights{
		Configured: fromSlotRequestRightsSetting(v.Configured),
		Effective:  fromEffectiveSlotRequestRights(v.Effective),
	}
}

func fromSlotRequestRightsSetting(v request.SlotRequestRightsSetting) gen.SlotRequestRightsSetting {
	return gen.SlotRequestRightsSetting{
		AutoApproveFor: mapNullable(v.AutoApproveFor, func(roles []request.SlotRequestRole) []gen.SlotRequestRole {
			return mapSlice(roles, func(role request.SlotRequestRole) gen.SlotRequestRole { return gen.SlotRequestRole(role) })
		}),
		RequestableBy: mapNullable(v.RequestableBy, func(roles []request.SlotRequestRole) []gen.SlotRequestRole {
			return mapSlice(roles, func(role request.SlotRequestRole) gen.SlotRequestRole { return gen.SlotRequestRole(role) })
		}),
	}
}

func fromEffectiveSlotRequestRights(v request.EffectiveSlotRequestRights) gen.EffectiveSlotRequestRights {
	return gen.EffectiveSlotRequestRights{
		AutoApproveFor: mapSlice(v.AutoApproveFor, func(role request.SlotRequestRole) gen.SlotRequestRole { return gen.SlotRequestRole(role) }),
		RequestableBy:  mapSlice(v.RequestableBy, func(role request.SlotRequestRole) gen.SlotRequestRole { return gen.SlotRequestRole(role) }),
	}
}

func fromIssue(v request.Issue) gen.Issue {
	return gen.Issue{
		CommentCount:  v.CommentCount,
		CreatedAt:     v.CreatedAt,
		EntityId:      v.EntityId,
		EpisodeNumber: v.EpisodeNumber,
		Id:            v.Id,
		ItemId:        v.ItemId,
		Kind:          gen.IssueKind(v.Kind),
		MediaKind:     gen.IssueMediaKind(v.MediaKind),
		Message:       v.Message,
		ReportedBy:    v.ReportedBy,
		ReporterName:  v.ReporterName,
		ResolvedAt:    v.ResolvedAt,
		ResolvedBy:    v.ResolvedBy,
		SeasonNumber:  v.SeasonNumber,
		SlotId:        v.SlotId,
		Status:        gen.IssueStatus(v.Status),
		TitleId:       v.TitleId,
		TitleName:     v.TitleName,
		UpdatedAt:     v.UpdatedAt,
	}
}

func fromIssuePage(v request.IssuePage) gen.IssuePage {
	return gen.IssuePage{
		Items:      mapSlice(v.Items, fromIssue),
		NextCursor: v.NextCursor,
	}
}

func fromIssueCommentList(v request.IssueCommentList) gen.IssueCommentList {
	return gen.IssueCommentList{
		Items: mapSlice(v.Items, fromIssueComment),
	}
}

func fromIssueComment(v request.IssueComment) gen.IssueComment {
	return gen.IssueComment{
		AuthorId:   v.AuthorId,
		AuthorName: v.AuthorName,
		CreatedAt:  v.CreatedAt,
		Id:         v.Id,
		IssueId:    v.IssueId,
		Message:    v.Message,
	}
}
