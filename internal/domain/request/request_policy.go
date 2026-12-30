package request

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

// ResolveRequestQuota applies the user, role and global settings in order.
// A missing row inherits. A present row with a nil Limit explicitly grants unlimited.
func ResolveRequestQuota(p access.Principal, kind slotdefinition.MediaKind, overrides repo.RequestQuotaOverrides) (request.Quota, error) {
	if err := slotdefinition.MediaKindValidator(kind); err != nil {
		return request.Quota{}, err
	}
	roles := RequestCreateRoles(p, string(kind))
	if len(roles) == 0 {
		return request.Quota{}, errors.New("no role grants request creation for kind")
	}
	if overrides.User != nil {
		return CheckRequestQuota(*overrides.User)
	}

	var candidates []request.Quota
	for _, role := range roles {
		q, ok := overrides.Roles[role]
		if !ok {
			continue
		}
		if _, err := CheckRequestQuota(q); err != nil {
			return request.Quota{}, fmt.Errorf("role %q: %w", role, err)
		}
		candidates = append(candidates, q)
	}
	if len(candidates) == 0 {
		if overrides.Global != nil {
			return CheckRequestQuota(*overrides.Global)
		}
		// Preserve the seven-day reporting window when no limit is set.
		return request.Quota{Days: 7}, nil
	}

	return MostGenerousRoleQuota(candidates)
}

func MostGenerousRoleQuota(candidates []request.Quota) (request.Quota, error) {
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

func CheckRequestQuota(q request.Quota) (request.Quota, error) {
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

// ResolveRequestSlotRights resolves one selected slot. A nil list inherits
// its IAM-069 default; an explicitly empty list grants no roles. The write
// authorizer still matches each list against create grants on the target.
func ResolveRequestSlotRights(defaultSlot bool, overrides RequestSlotRights) RequestSlotRights {
	rights := DefaultRequestSlotRights(defaultSlot)
	if overrides.RequestableBy != nil {
		rights.RequestableBy = overrides.RequestableBy
	}
	if overrides.AutoApproveFor != nil {
		rights.AutoApproveFor = overrides.AutoApproveFor
	}
	return rights
}
