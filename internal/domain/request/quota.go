package request

import (
	"errors"
	"fmt"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// Quota limits the units one user may request per media kind in a rolling
// window (IAM-080). A nil Limit is unlimited. The zero value is invalid, so an
// unresolved quota cannot be mistaken for an unlimited one.
type Quota struct {
	Limit *int64
	Days  int
}

func (q Quota) Validate() error {
	if q.Days <= 0 {
		return errors.New("quota requires a positive number of days")
	}
	if q.Limit != nil && *q.Limit < 0 {
		return errors.New("negative quota limit")
	}
	return nil
}

// Window is the rolling period, in fixed 24-hour days.
func (q Quota) Window() time.Duration { return time.Duration(q.Days) * 24 * time.Hour }

const (
	defaultQuotaDays      = 7
	requesterDefaultLimit = 10
)

// BuiltInQuota returns the most generous built-in default (IAM-081) among the
// roles whose assignments grant request:create for kind. The caller selects
// those assignments and applies any configured override first.
func BuiltInQuota(kind slotdefinition.MediaKind, roles []user.Role) (Quota, error) {
	if err := slotdefinition.MediaKindValidator(kind); err != nil {
		return Quota{}, err
	}
	if len(roles) == 0 {
		return Quota{}, errors.New("no role grants request creation")
	}
	quota := Quota{Days: defaultQuotaDays}
	limited := kind == slotdefinition.MediaKindMovie || kind == slotdefinition.MediaKindTv
	for _, role := range roles {
		switch role {
		case user.RoleRequester:
		case user.RoleOwner, user.RoleAdmin, user.RoleManager, user.RoleMember, user.RoleService:
			limited = false
		default:
			return Quota{}, fmt.Errorf("role %q does not grant request creation", role)
		}
	}
	if limited {
		limit := int64(requesterDefaultLimit)
		quota.Limit = &limit
	}
	return quota, nil
}

// QuotaUsage is a user's position for one media kind (IAM-084). Remaining is
// nil when the quota is unlimited. ResetsAt is when the oldest counted request
// leaves the window, or nil when no units are counted.
type QuotaUsage struct {
	Quota
	Used      int64
	Remaining *int64
	ResetsAt  *time.Time
}

// Charge is one counted request.
type Charge struct {
	CreatedAt time.Time
	Units     int64
}

// Measure sums charges the caller has already limited to the window.
func (q Quota) Measure(charges []Charge) QuotaUsage {
	usage := QuotaUsage{Quota: q}
	for _, charge := range charges {
		if charge.Units == 0 {
			continue
		}
		usage.Used += charge.Units
		if expiry := charge.CreatedAt.Add(q.Window()); usage.ResetsAt == nil || expiry.Before(*usage.ResetsAt) {
			usage.ResetsAt = &expiry
		}
	}
	if q.Limit != nil {
		remaining := max(0, *q.Limit-usage.Used)
		usage.Remaining = &remaining
	}
	return usage
}

// Admit returns a *QuotaError if units do not fit in the remaining quota.
func (u QuotaUsage) Admit(units int64) error {
	if u.Remaining != nil && units > *u.Remaining {
		return &QuotaError{Usage: u, Requested: units}
	}
	return nil
}

// QuotaError carries the quota_exceeded problem fields (IAM-083).
type QuotaError struct {
	Usage     QuotaUsage
	Requested int64
}

func (e *QuotaError) Error() string { return "request quota exceeded" }
