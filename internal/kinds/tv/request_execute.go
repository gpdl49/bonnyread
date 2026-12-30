package tv

import (
	"context"
	"errors"
	"reflect"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/follow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

type RequestExecutionOptions struct {
	Preset                   string
	SearchOnFulfil           bool
	SearchOnAddForNewFollows bool
	AuthorizedRootID         string
}

// RequestSearchTarget identifies a candidate for the caller's transactional
// acquisition and replay handling. The executor does not queue a search.
type RequestSearchTarget struct{ ItemSlotID int64 }

// ExecuteRequestPlan applies library effects in the caller's authorized
// transaction. It returns a deferred error only before its first write. The caller must return any error to roll back and complete
// any requested searches before recording fulfilment or a successful receipt.
func ExecuteRequestPlan(ctx context.Context, tx *store.Tx, intent request.Intent, plan *RequestPlan, opts RequestExecutionOptions, inspect RootInspection) ([]RequestSearchTarget, error) {
	current, err := PlanRequest(ctx, tx, intent, opts.Preset, opts.SearchOnFulfil)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(current, plan) {
		return nil, errors.New("TV request plan differs from the current catalog scope")
	}
	input, err := resolveRequestPlacement(ctx, tx, current, opts.AuthorizedRootID, inspect)
	if err != nil {
		return nil, err
	}
	// The request is the Title's Intent (DOM-052).
	input.IntentRecorded = true
	placement, err := tvcatalog.EnsureTVMonitoringTitleSlot(ctx, tx, input)
	if err != nil {
		return nil, err
	}
	if current.IncludeSpecials {
		if err := tx.Catalog.Title.Update().Where(title.IDEQ(placement.TitleID), title.IncludeSpecialsEQ(false)).SetIncludeSpecials(true).Exec(ctx); err != nil {
			return nil, err
		}
	}
	if current.FollowSeries {
		if err := ensurePlannedFollow(ctx, tx, current.SeriesID, current, opts.SearchOnAddForNewFollows); err != nil {
			return nil, err
		}
	}
	var searches []RequestSearchTarget
	for _, season := range current.Seasons {
		if err := ensurePlannedFollow(ctx, tx, season.SeasonID, current, opts.SearchOnAddForNewFollows); err != nil {
			return nil, err
		}
		for _, id := range season.EpisodeIDs {
			input.EpisodeID = id
			slot, err := monitorRequestedEpisode(ctx, tx, input, placement.ID)
			if err != nil {
				return nil, err
			}
			if current.SearchOnFulfil {
				searches = append(searches, RequestSearchTarget{ItemSlotID: slot.ID})
			}
		}
	}
	return searches, nil
}

// An existing Follow owns its search-on-add setting. The all preset requires
// its admission and monitoring policies to admit and monitor new members.
func ensurePlannedFollow(ctx context.Context, tx *store.Tx, id int64, plan *RequestPlan, searchOnAdd bool) error {
	policy := tvcatalog.TVFollowPolicy{Admission: follow.AdmissionAll, Monitor: follow.MonitorAll, SearchOnAdd: searchOnAdd}
	_, _, err := tvcatalog.EnsureTVFollow(ctx, tx, id, plan.SlotID, policy, plan.IncludeSpecials)
	if !errors.Is(err, catalogrow.ErrTVFollowConflict) {
		return err
	}
	compatible, readErr := tx.Catalog.Follow.Query().Where(follow.EntityIDEQ(id), follow.SlotDefinitionIDEQ(plan.SlotID), follow.AdmissionEQ(policy.Admission), follow.MonitorEQ(policy.Monitor)).Exist(ctx)
	if readErr != nil {
		return readErr
	}
	if compatible {
		return nil
	}
	return err
}

func resolveRequestPlacement(ctx context.Context, tx *store.Tx, plan *RequestPlan, authorizedRoot string, inspect RootInspection) (model.TVMonitoringInput, error) {
	input := model.TVMonitoringInput{SeriesID: plan.SeriesID, SlotDefinitionID: plan.SlotID, Monitored: true}
	current, err := tx.Catalog.TitleSlot.Query().Where(titleslot.SlotDefinitionIDEQ(plan.SlotID), titleslot.HasTitleWith(title.EntityIDEQ(plan.SeriesID))).Only(ctx)
	switch {
	case err == nil:
		if current.RootFolderID != authorizedRoot {
			return input, &request.BlockedFulfilment{Denial: request.Problem(404, "not_found", "Not found."), Reason: request.RequestFulfilmentReasonPlacementChanged}
		}
		if !current.Monitored {
			return input, request.BlockFulfilment(request.RequestFulfilmentReasonPlacementPaused, "The series placement is paused.")
		}
		input.RootFolderID, input.QualityProfileID, input.Path = current.RootFolderID, current.QualityProfileID, current.Path
	case ent.IsNotFound(err):
		if authorizedRoot != MonitoringRootID {
			return input, &request.BlockedFulfilment{Denial: request.Problem(404, "not_found", "Not found."), Reason: request.RequestFulfilmentReasonPlacementChanged}
		}
		// Reuse the configured P1 monitoring policy for a new placement.
		if plan.SlotID != MonitoringSlotID {
			return input, request.BlockFulfilment(request.RequestFulfilmentReasonPlacementInvalid, "The series has no placement in this slot, and the slot has no placement defaults.")
		}
		record, err := SeriesRecord(ctx, tx.Catalog, plan.SeriesID)
		if err != nil {
			return input, err
		}
		profile, err := ConfiguredProfile(ctx, tx.Catalog)
		if ent.IsNotFound(err) {
			return input, model.ErrTVMonitoringProfileUnavailable
		}
		if err != nil {
			return input, err
		}
		input = ConfiguredPlacement(plan.SeriesID, record.Value)
		input.QualityProfileID, input.Monitored = profile.ID, true
	default:
		return input, err
	}
	if err := tvcatalog.ValidateTVMonitoringBindings(ctx, tx, input); err != nil {
		return input, err
	}
	root, err := tx.Catalog.RootFolder.Get(ctx, input.RootFolderID)
	if err != nil {
		return input, err
	}
	if issue, _ := inspect(root); issue != "" {
		return input, request.DeferFulfilment(request.RequestFulfilmentReasonStorageUnavailable, "The series root is unavailable.")
	}
	return input, nil
}
