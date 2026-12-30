package request

import (
	"encoding/json"
	"time"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

// Types with JSON tags also preserve the existing operation receipts, audit
// diffs and notification payloads. Keep their serialized forms compatible.

type ApproveRequest struct {
	BypassQuota *bool   `json:"bypassQuota,omitempty"`
	SlotId      *string `json:"slotId,omitempty"`
}

type ConfiguredRequestQuota struct {
	Configured nullable.Nullable[NullableRequestQuotaSetting] `json:"configured"`
}

type CreateIssue struct {
	EntityId *string   `json:"entityId,omitempty"`
	ItemId   *string   `json:"itemId,omitempty"`
	Kind     IssueKind `json:"kind"`
	Message  string    `json:"message"`
	SlotId   *string   `json:"slotId,omitempty"`
	TitleId  string    `json:"titleId"`
}

type CreateIssueComment struct {
	Message string `json:"message"`
}

type CreateUserRequest struct {
	BypassQuota     *bool           `json:"bypassQuota,omitempty"`
	IncludeSpecials *bool           `json:"includeSpecials,omitempty"`
	Preset          *RequestPreset  `json:"preset,omitempty"`
	SearchOnFulfil  *bool           `json:"searchOnFulfil,omitempty"`
	SlotId          string          `json:"slotId"`
	Target          json.RawMessage `json:"target"`
}

type DeclineRequest struct {
	DeclineReason *string `json:"declineReason,omitempty"`
}

type EffectiveSlotRequestRights struct {
	AutoApproveFor []SlotRequestRole `json:"autoApproveFor"`
	RequestableBy  []SlotRequestRole `json:"requestableBy"`
}

type Issue struct {
	CommentCount  int            `json:"commentCount"`
	CreatedAt     time.Time      `json:"createdAt"`
	EntityId      *string        `json:"entityId,omitempty"`
	EpisodeNumber *int           `json:"episodeNumber,omitempty"`
	Id            string         `json:"id"`
	ItemId        *string        `json:"itemId,omitempty"`
	Kind          IssueKind      `json:"kind"`
	MediaKind     IssueMediaKind `json:"mediaKind"`
	Message       string         `json:"message"`
	ReportedBy    string         `json:"reportedBy"`
	ReporterName  *string        `json:"reporterName,omitempty"`
	ResolvedAt    *time.Time     `json:"resolvedAt,omitempty"`
	ResolvedBy    *string        `json:"resolvedBy,omitempty"`
	SeasonNumber  *int           `json:"seasonNumber,omitempty"`
	SlotId        *string        `json:"slotId,omitempty"`
	Status        IssueStatus    `json:"status"`
	TitleId       string         `json:"titleId"`
	TitleName     string         `json:"titleName"`
	UpdatedAt     time.Time      `json:"updatedAt"`
}

type IssueComment struct {
	AuthorId   string    `json:"authorId"`
	AuthorName *string   `json:"authorName,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
	Id         string    `json:"id"`
	IssueId    string    `json:"issueId"`
	Message    string    `json:"message"`
}

type IssueCommentList struct {
	Items []IssueComment `json:"items"`
}

type IssueKind string

type IssueMediaKind string

type IssuePage struct {
	Items      []Issue                   `json:"items"`
	NextCursor nullable.Nullable[string] `json:"nextCursor"`
}

type IssueStatus string

type KindQuota struct {
	Days      int                          `json:"days"`
	Limit     nullable.Nullable[int64]     `json:"limit"`
	Remaining nullable.Nullable[int64]     `json:"remaining"`
	ResetsAt  nullable.Nullable[time.Time] `json:"resetsAt"`
	Used      int64                        `json:"used"`
}

type ListIssuesParams struct {
	Limit   *int
	Cursor  *string
	Status  *IssueStatus
	TitleId *string
}

type ListUserRequestsParams struct {
	Limit   *int
	Cursor  *string
	Include *ListUserRequestsParamsInclude
}

type ListUserRequestsParamsInclude string

type NotificationIssueData struct {
	CommentId *string     `json:"commentId,omitempty"`
	IssueId   string      `json:"issueId"`
	Kind      IssueKind   `json:"kind"`
	Status    IssueStatus `json:"status"`
	TitleId   string      `json:"titleId"`
}

type NotificationRequestData struct {
	AutoApproved *bool                            `json:"autoApproved,omitempty"`
	MediaKind    NotificationRequestDataMediaKind `json:"mediaKind"`
	RequestId    string                           `json:"requestId"`
	SlotId       string                           `json:"slotId"`
	Status       NotificationRequestDataStatus    `json:"status"`
}

type NotificationRequestDataMediaKind string

type NotificationRequestDataStatus string

type NotificationRequestFulfilmentData struct {
	Reason    RequestFulfilmentReason `json:"reason"`
	RequestId string                  `json:"requestId"`
	State     RequestFulfilmentState  `json:"state"`
}

type NullableRequestQuotaSetting struct {
	Days  int                      `json:"days"`
	Limit nullable.Nullable[int64] `json:"limit"`
}

type QuotaTarget struct {
	Subject string
	Kind    slotdefinition.MediaKind
	ForUser bool
}

type RequestFulfilment struct {
	JobId  *string                  `json:"jobId,omitempty"`
	Reason *RequestFulfilmentReason `json:"reason,omitempty"`
	State  RequestFulfilmentState   `json:"state"`
}

type RequestFulfilmentReason string

type RequestFulfilmentState string

type RequestPage struct {
	Items      []UserRequest             `json:"items"`
	NextCursor nullable.Nullable[string] `json:"nextCursor"`
	TotalCount *int                      `json:"totalCount,omitempty"`
}

type RequestPreset string

type RequestQuotaSetting struct {
	Days  int                      `json:"days"`
	Limit nullable.Nullable[int64] `json:"limit"`
}

type RequestQuotas map[string]KindQuota

type RequestSlot struct {
	AutoApprove bool   `json:"autoApprove"`
	Default     bool   `json:"default"`
	Id          string `json:"id"`
	Name        string `json:"name"`
}

type RequestSlotList struct {
	Items []RequestSlot `json:"items"`
}

type SlotRequestRights struct {
	Configured SlotRequestRightsSetting   `json:"configured"`
	Effective  EffectiveSlotRequestRights `json:"effective"`
}

type SlotRequestRightsSetting struct {
	AutoApproveFor nullable.Nullable[[]SlotRequestRole] `json:"autoApproveFor"`
	RequestableBy  nullable.Nullable[[]SlotRequestRole] `json:"requestableBy"`
}

type SlotRequestRole string

type UserRequest struct {
	CreatedAt       time.Time            `json:"createdAt"`
	DecidedAt       *time.Time           `json:"decidedAt,omitempty"`
	DecidedBy       *string              `json:"decidedBy,omitempty"`
	DeclineReason   *string              `json:"declineReason,omitempty"`
	FulfilledAt     *time.Time           `json:"fulfilledAt,omitempty"`
	Fulfilment      *RequestFulfilment   `json:"fulfilment,omitempty"`
	Id              string               `json:"id"`
	IgnoreQuota     *bool                `json:"ignoreQuota,omitempty"`
	IncludeSpecials bool                 `json:"includeSpecials"`
	MediaKind       UserRequestMediaKind `json:"mediaKind"`
	Preset          *RequestPreset       `json:"preset,omitempty"`
	QuotaUnits      int64                `json:"quotaUnits"`
	RequestedBy     string               `json:"requestedBy"`
	SearchOnFulfil  *bool                `json:"searchOnFulfil,omitempty"`
	SlotId          string               `json:"slotId"`
	Status          UserRequestStatus    `json:"status"`
	Target          json.RawMessage      `json:"target"`
	WithdrawnAt     *time.Time           `json:"withdrawnAt,omitempty"`
	WithdrawnBy     *string              `json:"withdrawnBy,omitempty"`
}

type UserRequestMediaKind string

type UserRequestStatus string

type WriteConditions struct {
	IdempotencyKey string
	IfMatch        string
}

const (
	IssueKindAudio     IssueKind = "audio"
	IssueKindOther     IssueKind = "other"
	IssueKindSubtitles IssueKind = "subtitles"
	IssueKindVideo     IssueKind = "video"
)

func (v IssueKind) Valid() bool {
	switch v {
	case IssueKindAudio, IssueKindOther, IssueKindSubtitles, IssueKindVideo:
		return true
	default:
		return false
	}
}

const (
	IssueStatusIssueOpen     IssueStatus = "open"
	IssueStatusIssueResolved IssueStatus = "resolved"
)

func (v IssueStatus) Valid() bool {
	switch v {
	case IssueStatusIssueOpen, IssueStatusIssueResolved:
		return true
	default:
		return false
	}
}

const (
	RequestPresetAll RequestPreset = "all"
)

const (
	RequestFulfilmentBlocked   RequestFulfilmentState = "blocked"
	RequestFulfilmentFulfilled RequestFulfilmentState = "fulfilled"
	RequestFulfilmentStopped   RequestFulfilmentState = "stopped"
	RequestFulfilmentWaiting   RequestFulfilmentState = "waiting"
)

const (
	RequestFulfilmentReasonCatalogRemoved     RequestFulfilmentReason = "catalog_removed"
	RequestFulfilmentReasonJobDiscarded       RequestFulfilmentReason = "job_discarded"
	RequestFulfilmentReasonJobMissing         RequestFulfilmentReason = "job_missing"
	RequestFulfilmentReasonMetadataIncomplete RequestFulfilmentReason = "metadata_incomplete"
	RequestFulfilmentReasonMonitoringConflict RequestFulfilmentReason = "monitoring_conflict"
	RequestFulfilmentReasonPlacementChanged   RequestFulfilmentReason = "placement_changed"
	RequestFulfilmentReasonPlacementInvalid   RequestFulfilmentReason = "placement_invalid"
	RequestFulfilmentReasonPlacementPaused    RequestFulfilmentReason = "placement_paused"
	RequestFulfilmentReasonQueued             RequestFulfilmentReason = "queued"
	RequestFulfilmentReasonStorageUnavailable RequestFulfilmentReason = "storage_unavailable"
	RequestFulfilmentReasonTemporaryError     RequestFulfilmentReason = "temporary_error"
	RequestFulfilmentReasonUnsupportedRequest RequestFulfilmentReason = "unsupported_request"
	RequestFulfilmentReasonUnsupportedSeries  RequestFulfilmentReason = "unsupported_series"
)

func (v RequestFulfilmentReason) Valid() bool {
	switch v {
	case RequestFulfilmentReasonCatalogRemoved, RequestFulfilmentReasonJobDiscarded, RequestFulfilmentReasonJobMissing, RequestFulfilmentReasonMetadataIncomplete, RequestFulfilmentReasonMonitoringConflict, RequestFulfilmentReasonPlacementChanged, RequestFulfilmentReasonPlacementInvalid, RequestFulfilmentReasonPlacementPaused, RequestFulfilmentReasonQueued, RequestFulfilmentReasonStorageUnavailable, RequestFulfilmentReasonTemporaryError, RequestFulfilmentReasonUnsupportedRequest, RequestFulfilmentReasonUnsupportedSeries:
		return true
	default:
		return false
	}
}
