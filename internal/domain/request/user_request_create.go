package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"net/http"
	"strconv"
	"time"

	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// CreateUserRequest stores a request for a movie, or for a complete standard TV
// series or some of its seasons. A provider target is resolved to a catalog
// node first (resolveExternalRequest). Authorization precedes the replay
// lookup, and the exclusion, overlap and quota rules run in the inserting
// transaction.
//
// If the slot auto-approves one of the requester's roles in the target's scope
// (IAM-069), the same transaction also approves the request and fulfils it. If
// its root is unavailable, the transaction queues the fulfilment instead
// (DOM-068). If fulfilment is refused, nothing is stored: DOM-065 has no pending
// state for this case.
//
// Single episodes and stubs are refused.
func (app *App) CreateUserRequest(ctx context.Context, params gen.CreateUserRequestParams, body gen.CreateUserRequest) (RequestResult, error) {
	const op = "createUserRequest"
	var result RequestResult
	p := requestPrincipal(ctx)
	scope, external, err := requestScope(body)
	if err != nil {
		return result, err
	}
	var resolved *resolvedExternalTarget
	if external != nil {
		if resolved, err = app.resolveExternalRequest(ctx, p, *external); err != nil {
			return result, requestapi.RecordDenied(ctx, app.AuditDenied, op, err)
		}
	}
	bypass := body.BypassQuota != nil && *body.BypassQuota
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if resolved != nil {
			if err := resolved.apply(ctx, tx, &scope); err != nil {
				return err
			}
		}
		write, err := requestCreateWrite(ctx, tx, &scope, bypass)
		if err != nil {
			return err
		}
		return httpapi.WithAuthorizedRequestWrite(p, write, func(autoApprove bool) error {
			if err := requestKeyHeader(params.IdempotencyKey); err != nil {
				return err
			}
			receipt, prior, err := lookupRequestReceipt(ctx, tx, p.UserID, params.IdempotencyKey, op, "", body)
			if err != nil {
				return err
			}
			if prior != nil {
				if err := json.Unmarshal(prior.Response, &result); err != nil {
					return err
				}
				result.Replayed = true
				return nil
			}
			if err := checkRequestSupport(ctx, tx, p.UserID, scope, body); err != nil {
				return err
			}
			quota, err := requestQuota(ctx, tx, p, scope.Kind)
			if err != nil {
				return err
			}
			var preset *intent.Preset
			if body.Preset != nil {
				value := intent.Preset(*body.Preset)
				preset = &value
			}
			searchOnFulfil := body.SearchOnFulfil
			if searchOnFulfil == nil {
				// Only movies reach here without it.
				searchOnFulfil = new(true)
			}
			created, err := repo.CreateUserRequest(ctx, tx, repo.UserRequestInput{Requester: p.UserID, Scope: scope, Quota: quota,
				BypassQuota: bypass, Preset: preset, SearchOnFulfil: searchOnFulfil, Now: app.clock()})
			if err != nil {
				return requestRefusal(ctx, tx, p, err)
			}
			current, err := requestRecordQuery(tx.Catalog).Where(intent.IDEQ(created.ID)).Only(ctx)
			if err != nil {
				return err
			}
			if autoApprove {
				if current, err = app.approveAndFulfil(ctx, tx, current, p.UserID); err != nil {
					return err
				}
			}
			event := contract.RequestCreated
			if autoApprove {
				event = contract.RequestApproved
			}
			if err := publishRequestEvent(ctx, tx, event, current, p.UserID, autoApprove); err != nil {
				return err
			}
			view, err := app.requestView(ctx, tx, current)
			if err != nil {
				return err
			}
			resource, err := view.resource()
			if err != nil {
				return err
			}
			result = RequestResult{Body: &resource, ETag: view.tag()}
			if err := audit.Record(identity.AuditRecord{Action: "request:create", OperationID: op, TargetType: "request", TargetID: resource.Id, Outcome: auditevent.OutcomeOk,
				Diff: map[string]any{"to": current.Status, "quotaUnits": current.QuotaUnits, "bypassQuota": bypass, "autoApproved": autoApprove, "fulfilled": current.FulfilledAt != nil}}); err != nil {
				return err
			}
			snapshot, err := json.Marshal(result)
			if err != nil {
				return err
			}
			return receipt.save(ctx, tx, http.StatusCreated, snapshot)
		})
	})
	if err != nil {
		return RequestResult{}, requestapi.RecordDenied(ctx, app.AuditDenied, op, err)
	}
	return result, nil
}

// requestCreateWrite resolves the target and slot rights that authorize a
// creation in tx. TV discovery probes the same write (getTVRequestTarget).
func requestCreateWrite(ctx context.Context, tx *store.Tx, scope *request.Scope, bypass bool) (httpapi.RequestWrite, error) {
	target, slot, err := resolveRequestTarget(ctx, tx, scope)
	if err != nil {
		return httpapi.RequestWrite{}, err
	}
	write := httpapi.RequestWrite{Operation: "createUserRequest", Target: target, BypassQuota: bypass}
	if slot != nil {
		policy, err := repo.LoadRequestSlotPolicy(ctx, tx, slot.ID, slot.MediaKind)
		if err != nil {
			return httpapi.RequestWrite{}, err
		}
		write.SlotRights = requestpolicy.ResolveRequestSlotRights(policy.DefaultForRequests, httpapi.RequestSlotRights{RequestableBy: policy.RequestableBy, AutoApproveFor: policy.AutoApproveFor})
	}
	return write, nil
}

// requestScope reads the target strictly, since the generated union accepts
// either shape for any object. The media kind comes from the catalog later. A
// provider target is returned separately; its scope is filled in later.
func requestScope(body gen.CreateUserRequest) (request.Scope, *externalRequestTarget, error) {
	invalid := problem(422, "validation_failed", "Choose one catalog entity or item, or one provider id, and a slot.")
	scope := request.Scope{SlotID: body.SlotId, IncludeSpecials: body.IncludeSpecials != nil && *body.IncludeSpecials}
	raw, err := body.Target.MarshalJSON()
	if err != nil {
		return scope, nil, err
	}
	var target struct {
		EntityID       *string  `json:"entityId"`
		ItemID         *string  `json:"itemId"`
		ChildEntityIDs []string `json:"childEntityIds"`
		Provider       *string  `json:"provider"`
		ID             *string  `json:"id"`
		MediaKind      *string  `json:"mediaKind"`
		SeasonNumbers  []int    `json:"seasonNumbers"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&target) != nil || body.SlotId == "" {
		return scope, nil, invalid
	}
	parse := func(value string, id *int64) bool {
		n, err := strconv.ParseInt(value, 10, 64)
		*id = n
		return err == nil && n > 0 && strconv.FormatInt(n, 10) == value
	}
	if target.Provider != nil || target.ID != nil || target.MediaKind != nil || target.SeasonNumbers != nil {
		var id int64
		if target.Provider == nil || target.ID == nil || target.MediaKind == nil || target.EntityID != nil || target.ItemID != nil ||
			target.ChildEntityIDs != nil || !parse(*target.ID, &id) ||
			(*target.Provider != "tmdb" && *target.Provider != "tvdb") || (*target.MediaKind != access.KindMovie && *target.MediaKind != access.KindTV) {
			return scope, nil, invalid
		}
		seen := map[int]bool{}
		for _, number := range target.SeasonNumbers {
			if number < 0 || seen[number] {
				return scope, nil, invalid
			}
			seen[number] = true
		}
		return scope, &externalRequestTarget{Provider: *target.Provider, ID: *target.ID, MediaKind: *target.MediaKind, SeasonNumbers: target.SeasonNumbers}, nil
	}
	if (target.EntityID == nil) == (target.ItemID == nil) || (target.ItemID != nil && target.ChildEntityIDs != nil) {
		return scope, nil, invalid
	}
	if (target.EntityID != nil && !parse(*target.EntityID, &scope.EntityID)) || (target.ItemID != nil && !parse(*target.ItemID, &scope.ItemID)) {
		return scope, nil, invalid
	}
	for _, value := range target.ChildEntityIDs {
		var id int64
		if !parse(value, &id) {
			return scope, nil, invalid
		}
		scope.ChildEntityIDs = append(scope.ChildEntityIDs, id)
	}
	return scope, nil, nil
}

// resolveRequestTarget fills in the media kind and returns the authorization
// target. It is nil, and so reported as not found, if the catalog node or the
// slot is absent, or if they belong to different media kinds. A target that is
// not placed in the slot has no library groups, as in requestRoots.
func resolveRequestTarget(ctx context.Context, tx *store.Tx, scope *request.Scope) (*access.Target, *ent.SlotDefinition, error) {
	absent := func(err error) (*access.Target, *ent.SlotDefinition, error) {
		if ent.IsNotFound(err) {
			err = nil
		}
		return nil, nil, err
	}
	slot, err := tx.Catalog.SlotDefinition.Get(ctx, scope.SlotID)
	if err != nil {
		return absent(err)
	}
	var kind slotdefinition.MediaKind
	var known bool
	var seriesID int64
	if scope.EntityID != 0 {
		node, err := tx.Catalog.Entity.Get(ctx, scope.EntityID)
		if err != nil {
			return absent(err)
		}
		kind, known = repo.RequestEntityMedia(node.Kind)
		seriesID = node.ID
		if node.Kind == entity.KindSeason {
			if node.ParentID == nil {
				return nil, nil, nil
			}
			seriesID = *node.ParentID
		}
	} else {
		node, err := tx.Catalog.Item.Get(ctx, scope.ItemID)
		if err != nil {
			return absent(err)
		}
		kind, known = repo.RequestItemMedia(node.Kind)
		if kind == slotdefinition.MediaKindTv {
			episode, err := tx.Catalog.EpisodeInfo.Query().Where(episodeinfo.IDEQ(node.ID)).WithSeason().Only(ctx)
			if err != nil {
				return absent(err)
			}
			if parent := episode.Edges.Season.ParentID; parent != nil {
				seriesID = *parent
			}
		}
	}
	if !known || slot.MediaKind != kind {
		return nil, nil, nil
	}
	scope.Kind = kind
	target := &access.Target{Kind: string(kind)}
	if kind == slotdefinition.MediaKindTv {
		root, err := requestSeriesRoot(ctx, tx, seriesID, slot.ID)
		if err != nil {
			return nil, nil, err
		}
		if root != "" {
			if target.LibraryGroups, err = identity.RootLibraryGroups(ctx, tx.Catalog, []string{root}); err != nil {
				return nil, nil, err
			}
		}
	}
	return target, slot, nil
}

// requestSeriesRoot is the root folder that holds a series in one slot, or ""
// if the series has no placement there.
func requestSeriesRoot(ctx context.Context, tx *store.Tx, seriesID int64, slotID string) (string, error) {
	placement, err := tx.Catalog.TitleSlot.Query().Where(titleslot.SlotDefinitionIDEQ(slotID),
		titleslot.HasTitleWith(title.EntityIDEQ(seriesID), title.MediaKindEQ(title.MediaKindTv))).Only(ctx)
	if ent.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return placement.RootFolderID, nil
}

// checkRequestSupport refuses anything that approval could not fulfil, or
// that an exclusion covers, so that no units are charged for it.
func checkRequestSupport(ctx context.Context, tx *store.Tx, requester string, scope request.Scope, body gen.CreateUserRequest) error {
	excluded, err := repo.RequestExcluded(ctx, tx, scope.EntityID, scope.ItemID)
	if err != nil {
		return err
	}
	if excluded {
		return requestExcludedProblem()
	}
	if scope.Kind == slotdefinition.MediaKindMovie && scope.ItemID != 0 {
		return checkMovieRequestSupport(ctx, tx, scope, body)
	}
	if scope.Kind != slotdefinition.MediaKindTv || scope.EntityID == 0 {
		return problem(422, "validation_failed", "Only movies, TV series and seasons can be requested.")
	}
	if body.Preset == nil || *body.Preset != gen.RequestPresetAll {
		return problem(422, "validation_failed", "State the preset. Only all is supported.")
	}
	if body.SearchOnFulfil == nil {
		return problem(422, "validation_failed", "State searchOnFulfil.")
	}
	intent, err := request.New(requester, scope)
	if err != nil {
		return problem(422, "validation_failed", "The request scope is invalid.")
	}
	plan, err := planTVRequest(ctx, tx, intent, string(*body.Preset), *body.SearchOnFulfil)
	if err != nil {
		return err
	}
	if len(plan.Seasons) == 0 {
		return problem(409, "conflict", "The series has no known seasons to request.")
	}
	return nil
}

// checkMovieRequestSupport accepts a complete movie that is not yet monitored
// in the slot.
func checkMovieRequestSupport(ctx context.Context, tx *store.Tx, scope request.Scope, body gen.CreateUserRequest) error {
	if body.Preset != nil || (body.IncludeSpecials != nil && *body.IncludeSpecials) {
		return problem(422, "validation_failed", "A movie request takes no preset or includeSpecials.")
	}
	plan, err := store.PlanRequestedMovie(ctx, tx, scope.ItemID, scope.SlotID)
	switch {
	case errors.Is(err, store.ErrRequestedMovieNotComplete):
		return problem(409, "conflict", "The movie is not complete in the catalog.")
	case errors.Is(err, store.ErrMovieHasNoSlot):
		return problem(409, "conflict", "Configure a default movie root folder and a movie quality profile before requesting movies.")
	case err != nil:
		return err
	case plan.Monitored:
		return problem(409, "already_in_library", "This movie is already monitored in this slot.")
	}
	return nil
}

// requestQuota resolves the configured quota of a user (IAM-081). The quota
// reads use it too, so that they report what creation enforces.
func requestQuota(ctx context.Context, tx *store.Tx, p access.Principal, kind slotdefinition.MediaKind) (request.Quota, error) {
	overrides, err := repo.LoadRequestQuotas(ctx, tx, p.UserID, kind, httpapi.RequestCreateRoles(p, string(kind)))
	if err != nil {
		return request.Quota{}, err
	}
	return requestpolicy.ResolveRequestQuota(p, kind, overrides)
}

// requestProblem adds the draft contract's fields to a refusal.
type requestProblem struct {
	*httpapi.Problem
	quota   *request.QuotaError
	overlap []string
}

func (e *requestProblem) Unwrap() error { return e.Problem }

// ProblemBody implements httpapi.ExtendedProblem.
func (e *requestProblem) ProblemBody(instance string) any {
	uri, name := "https://bonnyread.dev/problems/"+e.Code, http.StatusText(e.Status)
	if e.quota == nil {
		return gen.RequestOverlapProblem{Type: uri, Title: name, Status: gen.RequestOverlapStatus(e.Status), Detail: e.Detail,
			Instance: instance, Code: gen.RequestOverlapCode(e.Code), RequestIds: e.overlap}
	}
	usage := e.quota.Usage
	resets := nullable.NewNullNullable[time.Time]()
	if usage.ResetsAt != nil {
		resets = nullable.NewNullableWithValue(usage.ResetsAt.UTC())
	}
	return gen.QuotaExceededProblem{Type: uri, Title: name, Status: gen.QuotaExceededStatus(e.Status), Detail: e.Detail, Instance: instance,
		Code: gen.QuotaExceededCode(e.Code), Limit: int(*usage.Limit), Used: int(usage.Used), Remaining: int(*usage.Remaining), ResetsAt: resets}
}

// requestRefusal translates a store refusal. It names only those overlapping
// requests that the principal may still read; they are the requester's own, but
// the series may have moved to another library or the credential may be capped.
func requestRefusal(ctx context.Context, tx *store.Tx, p access.Principal, err error) error {
	var quota *request.QuotaError
	if errors.As(err, &quota) {
		return &requestProblem{Problem: &httpapi.Problem{Status: 403, Code: "quota_exceeded", Detail: "The request exceeds the remaining quota."}, quota: quota}
	}
	var overlap *request.OverlapError
	if !errors.As(err, &overlap) {
		return err
	}
	ids := []string{}
	for _, n := range overlap.RequestIDs {
		id := strconv.FormatInt(n, 10)
		_, target, err := requestRow(ctx, tx, id)
		if err != nil {
			return err
		}
		if httpapi.AuthorizeRequestRead(p, target) == nil {
			ids = append(ids, id)
		}
	}
	return &requestProblem{Problem: &httpapi.Problem{Status: 409, Code: "request_overlap", Detail: "An active request already covers part of this scope."}, overlap: ids}
}
