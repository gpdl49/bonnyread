package app

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/request"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/store/ent/user"
)

// quotaOverrides contains backend-selected settings for one user and media kind.
// A missing row inherits. A present row with a nil Limit explicitly grants unlimited.
type quotaOverrides = store.RequestQuotaOverrides

func resolveRequestQuota(p httpapi.Principal, kind slotdefinition.MediaKind, overrides quotaOverrides) (request.Quota, error) {
	if err := slotdefinition.MediaKindValidator(kind); err != nil {
		return request.Quota{}, err
	}
	roles := httpapi.RequestCreateRoles(p, string(kind))
	if len(roles) == 0 {
		return request.Quota{}, errors.New("no role grants request creation for kind")
	}
	if overrides.User != nil {
		return checkedRequestQuota(*overrides.User)
	}

	var candidates []request.Quota
	for _, role := range roles {
		q, ok := overrides.Roles[role]
		if !ok {
			// Custom roles and the Requester's other kinds inherit the global
			// policy. The remaining built-in creators have explicit defaults.
			r := user.Role(role)
			if user.RoleValidator(r) != nil || r == user.RoleViewer ||
				(r == user.RoleRequester && kind != slotdefinition.MediaKindMovie && kind != slotdefinition.MediaKindTv) {
				continue
			}
			var err error
			q, err = request.BuiltInQuota(kind, []user.Role{r})
			if err != nil {
				return request.Quota{}, err
			}
		}
		if _, err := checkedRequestQuota(q); err != nil {
			return request.Quota{}, fmt.Errorf("role %q: %w", role, err)
		}
		candidates = append(candidates, q)
	}
	if len(candidates) == 0 {
		if overrides.Global != nil {
			return checkedRequestQuota(*overrides.Global)
		}
		// Built-in global fallback is unlimited, measured over seven days.
		return request.Quota{Days: 7}, nil
	}

	// Check all candidates: an unlimited third role may dominate two
	// otherwise incomparable finite windows. Equivalent admission rules with
	// different reporting windows still leave IAM-084 usage ambiguous.
	var best *request.Quota
	for i, q := range candidates {
		if !slices.ContainsFunc(candidates, func(other request.Quota) bool { return !allowsQuota(q, other) }) {
			if best != nil && best.Days != q.Days {
				return request.Quota{}, errors.New("equivalent role quotas have different reporting windows")
			}
			best = &candidates[i]
		}
	}
	if best == nil {
		return request.Quota{}, errors.New("applicable role quotas have incomparable rolling windows")
	}
	return *best, nil
}

func checkedRequestQuota(q request.Quota) (request.Quota, error) {
	if err := q.Validate(); err != nil {
		return request.Quota{}, err
	}
	if int64(q.Days) > math.MaxInt64/int64(24*time.Hour) {
		return request.Quota{}, errors.New("quota window exceeds supported duration")
	}
	return q, nil
}

// allowsQuota compares admission against the same existing charges, which
// may predate a policy change. With a shorter window and at least as many
// units, a always admits any positive request that b would admit.
func allowsQuota(a, b request.Quota) bool {
	if a.Limit == nil {
		return true
	}
	return b.Limit != nil && (*b.Limit == 0 || (a.Days <= b.Days && *a.Limit >= *b.Limit))
}

// resolveRequestSlotRights resolves one selected slot. A nil list inherits
// its IAM-069 default; an explicitly empty list grants no roles. The write
// authorizer still matches each list against create grants on the target.
func resolveRequestSlotRights(defaultSlot bool, overrides httpapi.RequestSlotRights) httpapi.RequestSlotRights {
	rights := httpapi.DefaultRequestSlotRights(defaultSlot)
	if overrides.RequestableBy != nil {
		rights.RequestableBy = overrides.RequestableBy
	}
	if overrides.AutoApproveFor != nil {
		rights.AutoApproveFor = overrides.AutoApproveFor
	}
	return rights
}
