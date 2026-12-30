package request

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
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
func (app *Service) CreateUserRequest(ctx context.Context, p access.Principal, key string, scope request.Scope, external *ExternalTarget, body CreateUserRequest) (RequestResult, error) {
	const op = "createUserRequest"
	var result RequestResult

	var err error
	var resolved ConfirmTarget
	if external != nil {
		if resolved, err = app.kinds.LookupExternal(ctx, p, *external); err != nil {
			return result, err
		}
	}
	bypass := body.BypassQuota != nil && *body.BypassQuota
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if resolved != nil {
			if err := resolved(ctx, tx, &scope); err != nil {
				return err
			}
		}
		write, err := CreateWrite(ctx, tx, &scope, bypass)
		if err != nil {
			return err
		}
		return withAuthorizedRequestWrite(p, write, func(autoApprove bool) error {
			if err := requestKeyHeader(key); err != nil {
				return err
			}
			receipt, prior, err := lookupRequestReceipt(ctx, tx, p.UserID, key, op, "", body)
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
			if err := app.CheckSupport(ctx, tx, p.UserID, scope, body); err != nil {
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
			current, err := RecordQuery(tx.Catalog).Where(intent.IDEQ(created.ID)).Only(ctx)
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
		return RequestResult{}, err
	}
	return result, nil
}

// requestCreateWrite resolves the target and slot rights that authorize a
// creation in tx. TV discovery probes the same write (getTVRequestTarget).
func CreateWrite(ctx context.Context, tx *store.Tx, scope *request.Scope, bypass bool) (RequestWrite, error) {
	target, slot, err := resolveRequestTarget(ctx, tx, scope)
	if err != nil {
		return RequestWrite{}, err
	}
	write := RequestWrite{Operation: "createUserRequest", Target: target, BypassQuota: bypass}
	if slot != nil {
		policy, err := repo.LoadRequestSlotPolicy(ctx, tx, slot.ID, slot.MediaKind)
		if err != nil {
			return RequestWrite{}, err
		}
		write.SlotRights = ResolveRequestSlotRights(policy.DefaultForRequests, RequestSlotRights{RequestableBy: policy.RequestableBy, AutoApproveFor: policy.AutoApproveFor})
	}
	return write, nil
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
		root, err := SeriesRoot(ctx, tx, seriesID, slot.ID)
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
func SeriesRoot(ctx context.Context, tx *store.Tx, seriesID int64, slotID string) (string, error) {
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

func requestQuota(ctx context.Context, tx *store.Tx, p access.Principal, kind slotdefinition.MediaKind) (request.Quota, error) {
	overrides, err := repo.LoadRequestQuotas(ctx, tx, p.UserID, kind, RequestCreateRoles(p, string(kind)))
	if err != nil {
		return request.Quota{}, err
	}
	return ResolveRequestQuota(p, kind, overrides)
}

// requestRefusal translates a store refusal. It names only those overlapping
// requests that the principal may still read; they are the requester's own, but
// the series may have moved to another library or the credential may be capped.
func requestRefusal(ctx context.Context, tx *store.Tx, p access.Principal, err error) error {
	var quota *request.QuotaError
	if errors.As(err, &quota) {
		return &Refusal{Denial: &access.Denial{Status: 403, Code: "quota_exceeded", Detail: "The request exceeds the remaining quota."}, Quota: quota}
	}
	var overlap *request.OverlapError
	if !errors.As(err, &overlap) {
		return err
	}
	ids := []string{}
	for _, n := range overlap.RequestIDs {
		id := strconv.FormatInt(n, 10)
		_, target, err := RequestRow(ctx, tx, id)
		if err != nil {
			return err
		}
		if AuthorizeRequestRead(p, target) == nil {
			ids = append(ids, id)
		}
	}
	return &Refusal{Denial: &access.Denial{Status: 409, Code: "request_overlap", Detail: "An active request already covers part of this scope."}, Overlap: ids}
}

func (app *Service) CheckSupport(ctx context.Context, tx *store.Tx, requester string, scope request.Scope, body CreateUserRequest) error {
	excluded, err := repo.RequestExcluded(ctx, tx, scope.EntityID, scope.ItemID)
	if err != nil {
		return err
	}
	if excluded {
		return problem(409, "request_excluded", "This title is excluded from requests.")
	}
	return app.kinds.CheckSupport(ctx, tx, requester, scope, body)
}
