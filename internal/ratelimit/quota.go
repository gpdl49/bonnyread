package ratelimit

import (
	"math"
	"slices"
	"time"
)

// bucket is one rate_limit_usage row.
type bucket struct {
	quota string
	start int64 // Unix seconds
	lane  string
}

// width is the size of the buckets that make up a rolling window.
func (quota Quota) width() time.Duration {
	switch quota.Window {
	case time.Minute:
		return time.Second
	case time.Hour:
		return time.Minute
	case Week, Month:
		return Day // UTC days: at most 8 or 31 buckets per lane
	default:
		return time.Hour
	}
}

// span is the longest time a bucket counts after its start.
func (quota Quota) span() time.Duration {
	if quota.Reset != nil {
		return 25 * time.Hour // a day that gains an hour at a DST change
	}
	return quota.Window + quota.width()
}

func (quota Quota) location() *time.Location {
	if quota.Reset.Location == nil {
		return time.UTC
	}
	return quota.Reset.Location
}

// period returns the reset period that contains at.
func (quota Quota) period(at time.Time) (start, end time.Time) {
	location := quota.location()
	year, month, day := at.In(location).Date()
	reset := func(offset int) time.Time {
		return time.Date(year, month, day+offset, 0, 0, int(quota.Reset.At/time.Second), 0, location)
	}
	if reset(0).After(at) {
		return reset(-1), reset(0)
	}
	return reset(0), reset(1)
}

func (quota Quota) bucketStart(at time.Time) int64 {
	if quota.Reset != nil {
		start, _ := quota.period(at)
		return start.Unix()
	}
	return at.Truncate(quota.width()).Unix()
}

// expiry says when a bucket leaves the window that is evaluated at at. A
// rolling bucket counts while any request in it can be younger than the
// window, so the limiter errs on the side of the upstream service.
func (quota Quota) expiry(start int64, at time.Time) (time.Time, bool) {
	if quota.Reset != nil {
		periodStart, periodEnd := quota.period(at)
		return periodEnd, start == periodStart.Unix()
	}
	expiry := time.Unix(start, 0).Add(quota.span())
	return expiry, expiry.After(at)
}

// admits reports whether lane may make one more request against a quota of
// limit, given the window's use per lane.
func admits(limit int, lanes []Lane, name string, used map[string]int) bool {
	total := 0
	for _, count := range used {
		total += count
	}
	if total >= limit {
		return false
	}
	self := slices.IndexFunc(lanes, func(lane Lane) bool { return lane.Name == name })
	if self < 0 {
		return true
	}
	// held is the unused part of the protected reserves. reserved is their
	// full size, which is what a lane's cap is measured after.
	held, reserved := 0, 0
	for i, lane := range lanes {
		if i == self || i > self && lane.Name != LaneInteractive {
			continue
		}
		share := int(math.Ceil(lane.Reserve*float64(limit) - epsilon))
		reserved += share
		held += max(0, share-used[lane.Name])
	}
	if total+held >= limit {
		return false
	}
	capShare := lanes[self].Cap
	return capShare == 0 || used[name] < int(math.Floor(capShare*float64(max(0, limit-reserved))+epsilon))
}

// check evaluates every quota of config at at. It returns nil or the denial
// with the earliest time at which all denying quotas have capacity again.
func (config KeyConfig) check(lane string, at time.Time, usage map[bucket]int) *ErrBudget {
	var denial *ErrBudget
	for _, quota := range config.Quotas {
		if quota.CountOnly {
			continue
		}
		type counted struct {
			expiry time.Time
			lane   string
			used   int
		}
		var window []counted
		used := map[string]int{}
		for key, count := range usage {
			if key.quota != quota.Name {
				continue
			}
			if expiry, ok := quota.expiry(key.start, at); ok {
				window = append(window, counted{expiry, key.lane, count})
				used[key.lane] += count
			}
		}
		if admits(quota.Limit, config.Lanes, lane, used) {
			continue
		}
		// Drop buckets in expiry order until the lane fits. A lane whose
		// share rounds to nothing never fits.
		slices.SortFunc(window, func(a, b counted) int { return a.expiry.Compare(b.expiry) })
		var retry time.Time
		for i := 0; i < len(window); i++ {
			used[window[i].lane] -= window[i].used
			if (i+1 == len(window) || !window[i+1].expiry.Equal(window[i].expiry)) &&
				admits(quota.Limit, config.Lanes, lane, used) {
				retry = window[i].expiry
				break
			}
		}
		if retry.IsZero() {
			if quota.Reset != nil {
				_, retry = quota.period(at)
			} else {
				retry = at.Add(quota.span())
			}
		}
		if denial == nil || retry.After(denial.RetryAt) {
			denial = &ErrBudget{Key: config.Key, Lane: lane, Quota: quota.Name, RetryAt: retry}
		}
	}
	return denial
}

// oldest is the earliest bucket start that can still count at at.
func (config KeyConfig) oldest(at time.Time) int64 {
	var longest time.Duration
	for _, quota := range config.Quotas {
		longest = max(longest, quota.span())
	}
	return at.Add(-longest).Unix()
}
