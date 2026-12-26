package ratelimit

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"
)

// Scope says who shares a key's limits (PLT-127).
type Scope string

const (
	// Global is one limit for the whole cluster, kept in the database.
	Global Scope = "global"
	// PerNode is a limit per egress IP, kept in memory on each node.
	PerNode Scope = "per_node"
)

// LaneInteractive must have a reserve on every key with lanes or quotas
// (PLT-130).
const LaneInteractive = "interactive"

// Day, Week and Month are the long rolling windows. They are not calendar
// periods: a week is any 7 days and a month any 30 days.
const (
	Day   = 24 * time.Hour
	Week  = 7 * Day
	Month = 30 * Day
)

// DailyReset is a quota window that starts afresh at a local time of day.
type DailyReset struct {
	At       time.Duration  // offset from local midnight, below 24 h
	Location *time.Location // nil means UTC
}

// Quota is a named window with a request limit (PLT-129). Set either Window
// (a rolling time.Minute, time.Hour, Day, Week or Month) or Reset.
type Quota struct {
	Name  string
	Limit int
	// CountOnly records usage without ever denying, so that a limit set later
	// sees the recent requests. Limit is ignored.
	CountOnly bool
	// IgnoreLanes lets every lane use the whole limit: lane reserves and
	// caps shape only the other quotas of the key. Use it for a quota that
	// one lane owns, such as an indexer's grab budget.
	IgnoreLanes bool
	Window      time.Duration
	Reset       *DailyReset
}

// Lane is a traffic class. KeyConfig.Lanes lists them from the highest
// priority to the lowest.
type Lane struct {
	Name string
	// Reserve is the share of each quota (0 to 1) that lower lanes may not
	// consume. The interactive reserve also holds against higher lanes, so
	// that no other lane can starve user actions.
	Reserve float64
	// Cap is the maximum share of what remains after the reserves protected
	// against this lane. Zero means all of it.
	Cap float64
}

// KeyConfig describes one rate key.
type KeyConfig struct {
	Key   string
	Scope Scope
	// Interval is the minimum time between two requests. Zero means none.
	Interval time.Duration
	Quotas   []Quota
	Lanes    []Lane
}

func (config KeyConfig) validate() error {
	invalid := func(format string, args ...any) error {
		return fmt.Errorf("rate key %q: "+format, append([]any{config.Key}, args...)...)
	}
	if config.Key == "" || len(config.Key) > 255 {
		return errors.New("rate key must have 1 to 255 bytes")
	}
	if config.Scope != Global && config.Scope != PerNode {
		return invalid("unknown scope %q", config.Scope)
	}
	if config.Interval < 0 {
		return invalid("negative interval")
	}
	quotas := map[string]bool{}
	for _, quota := range config.Quotas {
		if quota.Name == "" || quotas[quota.Name] {
			return invalid("quota names must be set and unique")
		}
		quotas[quota.Name] = true
		if quota.Limit <= 0 && !quota.CountOnly {
			return invalid("quota %q needs a positive limit", quota.Name)
		}
		if quota.Reset != nil {
			if quota.Window != 0 || quota.Reset.At < 0 || quota.Reset.At >= Day {
				return invalid("quota %q needs a reset time within a day and no window", quota.Name)
			}
		} else if !slices.Contains([]time.Duration{time.Minute, time.Hour, Day, Week, Month}, quota.Window) {
			return invalid("quota %q needs a minute, hour, day, week or month window", quota.Name)
		}
	}
	if len(config.Quotas) == 0 && len(config.Lanes) == 0 {
		return nil
	}
	lanes := map[string]bool{}
	reserved, interactive := 0.0, false
	for _, lane := range config.Lanes {
		if lane.Name == "" || lanes[lane.Name] {
			return invalid("lane names must be set and unique")
		}
		lanes[lane.Name] = true
		if !(lane.Reserve >= 0 && lane.Reserve <= 1 && lane.Cap >= 0 && lane.Cap <= 1) {
			return invalid("lane %q shares must be between 0 and 1", lane.Name)
		}
		reserved += lane.Reserve
		interactive = interactive || lane.Name == LaneInteractive && lane.Reserve > 0
	}
	if !interactive {
		return invalid("the interactive lane must have a reserve")
	}
	if reserved > 1+epsilon {
		return invalid("lane reserves exceed the quota")
	}
	return nil
}

func (config KeyConfig) clone() KeyConfig {
	config.Quotas = slices.Clone(config.Quotas)
	for i, quota := range config.Quotas {
		if quota.Reset != nil {
			reset := *quota.Reset
			config.Quotas[i].Reset = &reset
		}
	}
	config.Lanes = slices.Clone(config.Lanes)
	return config
}

func (config KeyConfig) hasLane(name string) bool {
	return name != "" && (len(config.Lanes) == 0 ||
		slices.ContainsFunc(config.Lanes, func(lane Lane) bool { return lane.Name == name }))
}

const epsilon = 1e-9

// storedQuota and storedLane are the JSON columns of rate_limit_key.
type storedQuota struct {
	Name      string `json:"name"`
	Limit     int    `json:"limit"`
	CountOnly bool   `json:"count_only,omitempty"`
	Unlaned   bool   `json:"ignore_lanes,omitempty"`
	WindowS   int64  `json:"window_s,omitempty"`
	ResetAtS  *int64 `json:"reset_at_s,omitempty"`
	Timezone  string `json:"timezone,omitempty"`
}

type storedLane struct {
	Name    string  `json:"name"`
	Reserve float64 `json:"reserve"`
	Cap     float64 `json:"cap"`
}

func (config KeyConfig) columns() (quotas, lanes string, err error) {
	storedQuotas := []storedQuota{}
	for _, quota := range config.Quotas {
		stored := storedQuota{Name: quota.Name, Limit: quota.Limit, CountOnly: quota.CountOnly, Unlaned: quota.IgnoreLanes, WindowS: int64(quota.Window / time.Second)}
		if quota.Reset != nil {
			at := int64(quota.Reset.At / time.Second)
			stored.ResetAtS, stored.Timezone = &at, quota.location().String()
		}
		storedQuotas = append(storedQuotas, stored)
	}
	storedLanes := []storedLane{}
	for _, lane := range config.Lanes {
		storedLanes = append(storedLanes, storedLane(lane))
	}
	q, err := json.Marshal(storedQuotas)
	if err != nil {
		return "", "", err
	}
	l, err := json.Marshal(storedLanes)
	return string(q), string(l), err
}

func (config KeyConfig) intervalMillis() int64 {
	return int64(math.Ceil(float64(config.Interval) / float64(time.Millisecond)))
}
