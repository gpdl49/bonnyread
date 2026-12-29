package ratelimit

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/metrics/series/seriestest"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

// catalogs runs a test on SQLite and on PostgreSQL. open returns a new
// Limiter with its own Store. On PostgreSQL every call is another node. On
// SQLite it closes the previous Store, as a restart does.
func catalogs(t *testing.T, test func(t *testing.T, postgres bool, open func() *Limiter)) {
	t.Run("sqlite", func(t *testing.T) {
		directory := t.TempDir()
		var previous *store.Store
		t.Cleanup(func() {
			if previous != nil {
				_ = previous.Close()
			}
		})
		test(t, false, func() *Limiter {
			if previous != nil {
				if err := previous.Close(); err != nil {
					t.Fatal(err)
				}
			}
			db, err := store.Open(t.Context(), directory)
			if err != nil {
				previous = nil
				t.Fatal(err)
			}
			previous = db
			return New(db.State.DB)
		})
	})
	t.Run("postgres", func(t *testing.T) {
		config := store.PostgreSQL(storetest.PostgresDSN(t))
		test(t, true, func() *Limiter {
			db, err := store.OpenConfigured(t.Context(), t.TempDir(), config, store.BackupOptions{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			return New(db.State.DB)
		})
	})
}

func register(t *testing.T, config KeyConfig, limiters ...*Limiter) {
	t.Helper()
	for _, limiter := range limiters {
		if err := limiter.Register(t.Context(), config); err != nil {
			t.Fatal(err)
		}
	}
}

func acquire(t *testing.T, limiter *Limiter, key, lane string) Reservation {
	t.Helper()
	reservation, err := limiter.Acquire(t.Context(), key, lane)
	if err != nil {
		t.Fatal(err)
	}
	return reservation
}

func denied(t *testing.T, limiter *Limiter, key, lane string) *ErrBudget {
	t.Helper()
	_, err := limiter.Acquire(t.Context(), key, lane)
	var budget *ErrBudget
	if !errors.As(err, &budget) {
		t.Fatalf("Acquire(%s, %s) = %v, want ErrBudget", key, lane, err)
	}
	return budget
}

// lanes reserve one request in four for interactive use.
var lanes = []Lane{{Name: LaneInteractive, Reserve: 0.25}, {Name: "background"}}

func quota(limit int, window time.Duration) []Quota {
	return []Quota{{Name: "window", Limit: limit, Window: window}}
}

func TestRateLimitSpacingSerializesSlots(t *testing.T) {
	catalogs(t, func(t *testing.T, postgres bool, open func() *Limiter) {
		first := open()
		second := first
		if postgres {
			second = open()
		}
		const interval = 100 * time.Millisecond
		register(t, KeyConfig{Key: "spaced", Scope: Global, Interval: interval}, first, second)
		var wg sync.WaitGroup
		slots := make([]time.Time, 6)
		start := time.Now()
		for i := range slots {
			limiter := first
			if i%2 == 1 {
				limiter = second
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				reservation, err := limiter.Acquire(t.Context(), "spaced", "any")
				if err != nil {
					t.Error(err)
				}
				slots[i] = reservation.Slot
			}()
		}
		wg.Wait()
		slices.SortFunc(slots, time.Time.Compare)
		for i := 1; i < len(slots); i++ {
			if gap := slots[i].Sub(slots[i-1]); gap < interval {
				t.Errorf("slots %d and %d are %s apart", i-1, i, gap)
			}
		}
		if elapsed := time.Since(start); elapsed < 5*interval {
			t.Errorf("callers did not wait for their slots: %s", elapsed)
		}
	})
}

func TestRateLimitDeadlineConsumesNothing(t *testing.T) {
	catalogs(t, func(t *testing.T, _ bool, open func() *Limiter) {
		limiter := open()
		register(t, KeyConfig{Key: "slow", Scope: Global, Interval: time.Hour, Quotas: quota(2, time.Hour), Lanes: lanes}, limiter)
		first := acquire(t, limiter, "slow", LaneInteractive)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		for range 2 {
			_, err := limiter.Acquire(ctx, "slow", LaneInteractive)
			var deadline *ErrDeadline
			if !errors.As(err, &deadline) || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Acquire = %v, want ErrDeadline", err)
			}
			// A rejected caller does not push the next slot back.
			if got := deadline.Slot.Sub(first.Slot); got != time.Hour {
				t.Fatalf("next slot is %s after the first", got)
			}
		}
		var used int
		if err := limiter.db.QueryRow("SELECT sum(used) FROM rate_limit_usage").Scan(&used); err != nil {
			t.Fatal(err)
		}
		if used != 1 {
			t.Fatalf("used = %d, want 1", used)
		}
	})
}

func TestRateLimitQuotaAcrossNodesAndReopen(t *testing.T) {
	catalogs(t, func(t *testing.T, postgres bool, open func() *Limiter) {
		config := KeyConfig{Key: "quota", Scope: Global, Quotas: quota(8, time.Hour), Lanes: lanes}
		first := open()
		register(t, config, first)
		second := first
		if postgres {
			second = open()
			register(t, config, second)
		}
		// Concurrent callers on both nodes cannot over-run the limit.
		var wg sync.WaitGroup
		results := make(chan error, 12)
		for i := range 12 {
			limiter := first
			if i%2 == 1 {
				limiter = second
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := limiter.Acquire(t.Context(), "quota", LaneInteractive)
				results <- err
			}()
		}
		wg.Wait()
		close(results)
		granted := 0
		for err := range results {
			var budget *ErrBudget
			switch {
			case err == nil:
				granted++
			case !errors.As(err, &budget):
				t.Fatal(err)
			}
		}
		if granted != 8 {
			t.Fatalf("granted = %d, want 8", granted)
		}
		reopened := open()
		register(t, config, reopened)
		denied(t, reopened, "quota", LaneInteractive)
	})
}

func TestRateLimitLanes(t *testing.T) {
	catalogs(t, func(t *testing.T, _ bool, open func() *Limiter) {
		limiter := open()
		register(t, KeyConfig{Key: "lanes", Scope: Global, Quotas: quota(4, Day), Lanes: lanes}, limiter)
		for range 3 {
			acquire(t, limiter, "lanes", "background")
		}
		if budget := denied(t, limiter, "lanes", "background"); budget.Lane != "background" || budget.Quota != "window" {
			t.Fatalf("denial = %+v", budget)
		}
		acquire(t, limiter, "lanes", LaneInteractive)
		denied(t, limiter, "lanes", LaneInteractive)
		if _, err := limiter.Acquire(t.Context(), "lanes", "other"); err == nil {
			t.Fatal("an unknown lane was admitted")
		}
	})
}

func TestRateLimitRetryAtFirstExpiringBucket(t *testing.T) {
	catalogs(t, func(t *testing.T, _ bool, open func() *Limiter) {
		limiter := open()
		register(t, KeyConfig{Key: "retry", Scope: Global, Quotas: quota(4, time.Hour), Lanes: lanes}, limiter)
		// Buckets 30 and 10 minutes old, relative to the current minute so
		// that the database clock can evaluate them too.
		minute := time.Now().Truncate(time.Minute)
		older, newer := minute.Add(-30*time.Minute), minute.Add(-10*time.Minute)
		for _, seed := range []struct {
			start time.Time
			lane  string
			used  int
		}{{older, "background", 1}, {newer, "background", 2}, {minute.Add(-2 * time.Hour), "background", 50}} {
			if _, err := limiter.db.Exec(store.Bind(limiter.postgres,
				"INSERT INTO rate_limit_usage (key, quota, bucket_start, lane, used) VALUES ('retry', 'window', ?, ?, ?)"),
				seed.start.Unix(), seed.lane, seed.used); err != nil {
				t.Fatal(err)
			}
		}
		if budget := denied(t, limiter, "retry", "background"); !budget.RetryAt.Equal(older.Add(61 * time.Minute)) {
			t.Fatalf("RetryAt = %s, want %s", budget.RetryAt, older.Add(61*time.Minute))
		}
		// The housekeeper removes only the bucket past the window.
		deleted, err := limiter.Prune(t.Context(), time.Time{})
		if err != nil || deleted != 1 {
			t.Fatalf("Prune = %d, %v", deleted, err)
		}
		acquire(t, limiter, "retry", LaneInteractive)
		if budget := denied(t, limiter, "retry", LaneInteractive); !budget.RetryAt.Equal(older.Add(61 * time.Minute)) {
			t.Fatalf("interactive RetryAt = %s", budget.RetryAt)
		}
	})
}

func TestRateLimitCooldown(t *testing.T) {
	catalogs(t, func(t *testing.T, postgres bool, open func() *Limiter) {
		first := open()
		second := first
		if postgres {
			second = open()
		}
		register(t, KeyConfig{Key: "cool", Scope: Global}, first, second)
		register(t, KeyConfig{Key: "other", Scope: Global}, first, second)
		acquire(t, second, "cool", "any")
		if err := first.Cooldown(t.Context(), "cool", time.Hour, "429"); err != nil {
			t.Fatal(err)
		}
		// A shorter cooldown does not replace a longer one.
		if err := second.Cooldown(t.Context(), "cool", time.Second, "503"); err != nil {
			t.Fatal(err)
		}
		_, err := second.Acquire(t.Context(), "cool", "any")
		var cooldown *ErrCooldown
		if !errors.As(err, &cooldown) || cooldown.Reason != "429" || time.Until(cooldown.Until) < 50*time.Minute {
			t.Fatalf("Acquire = %v, %+v", err, cooldown)
		}
		acquire(t, second, "other", "any")
	})
}

func TestRateLimitCooldownStopsQueuedCaller(t *testing.T) {
	catalogs(t, func(t *testing.T, postgres bool, open func() *Limiter) {
		first := open()
		second := first
		if postgres {
			second = open()
		}
		register(t, KeyConfig{Key: "queued", Scope: Global, Interval: time.Second}, first, second)
		acquire(t, first, "queued", "any")
		result := make(chan error, 1)
		go func() {
			_, err := first.Acquire(t.Context(), "queued", "any")
			result <- err
		}()
		time.Sleep(200 * time.Millisecond)
		if err := second.Cooldown(t.Context(), "queued", time.Hour, "429"); err != nil {
			t.Fatal(err)
		}
		var cooldown *ErrCooldown
		if err := <-result; !errors.As(err, &cooldown) {
			t.Fatalf("queued Acquire = %v, want ErrCooldown", err)
		}
	})
}

func TestRateLimitPerNodeIsIsolated(t *testing.T) {
	catalogs(t, func(t *testing.T, postgres bool, open func() *Limiter) {
		config := KeyConfig{Key: "egress", Scope: PerNode, Interval: time.Hour, Quotas: quota(2, time.Hour),
			Lanes: []Lane{{Name: LaneInteractive, Reserve: 0.5}}}
		first := open()
		register(t, config, first)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		acquire(t, first, "egress", LaneInteractive)
		var deadline *ErrDeadline
		if _, err := first.Acquire(ctx, "egress", LaneInteractive); !errors.As(err, &deadline) {
			t.Fatalf("Acquire = %v, want ErrDeadline", err)
		}
		if !postgres {
			return
		}
		second := open()
		register(t, config, second)
		acquire(t, second, "egress", LaneInteractive)
		if err := first.Cooldown(t.Context(), "egress", time.Hour, "429"); err != nil {
			t.Fatal(err)
		}
		var cooldown *ErrCooldown
		secondCtx, cancelSecond := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancelSecond()
		if _, err := second.Acquire(secondCtx, "egress", LaneInteractive); !errors.As(err, &deadline) || errors.As(err, &cooldown) {
			t.Fatalf("Acquire on the other node = %v, want its own spacing only", err)
		}
		var rows int
		if err := first.db.QueryRow("SELECT count(*) FROM rate_limit_usage").Scan(&rows); err != nil || rows != 0 {
			t.Fatalf("per_node usage rows = %d, %v", rows, err)
		}
	})
}

func TestRateLimitDeletingKeyCascades(t *testing.T) {
	catalogs(t, func(t *testing.T, _ bool, open func() *Limiter) {
		limiter := open()
		register(t, KeyConfig{Key: "gone", Scope: Global, Quotas: quota(4, time.Minute), Lanes: lanes}, limiter)
		acquire(t, limiter, "gone", LaneInteractive)
		if _, err := limiter.db.Exec("DELETE FROM rate_limit_key"); err != nil {
			t.Fatal(err)
		}
		var rows int
		if err := limiter.db.QueryRow("SELECT count(*) FROM rate_limit_usage").Scan(&rows); err != nil || rows != 0 {
			t.Fatalf("usage rows = %d, %v", rows, err)
		}
	})
}

func TestRateLimitDailyReset(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatal(err)
	}
	config := KeyConfig{Key: "daily", Scope: Global, Lanes: lanes,
		Quotas: []Quota{{Name: "day", Limit: 1, Reset: &DailyReset{At: 3 * time.Hour, Location: zone}}}}
	directory := t.TempDir()
	db, err := store.Open(t.Context(), directory)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	limiter := New(db.State.DB)
	now := time.Date(2026, 12, 25, 23, 0, 0, 0, zone)
	limiter.Now = func() time.Time { return now }
	register(t, config, limiter)
	acquire(t, limiter, "daily", LaneInteractive)
	reset := time.Date(2026, 12, 26, 3, 0, 0, 0, zone)
	if budget := denied(t, limiter, "daily", LaneInteractive); !budget.RetryAt.Equal(reset) {
		t.Fatalf("RetryAt = %s, want %s", budget.RetryAt, reset)
	}
	now = reset
	acquire(t, limiter, "daily", LaneInteractive)
	denied(t, limiter, "daily", LaneInteractive)
}

func TestRateLimitAdmission(t *testing.T) {
	// The acquisition classes of ACQ-066 with a limit of 20 and 4 RSS polls.
	classes := []Lane{{Name: "rss", Reserve: 0.2}, {Name: LaneInteractive, Reserve: 0.1},
		{Name: "automatic"}, {Name: "backlog", Cap: 0.5}}
	for lane, want := range map[string]int{
		"rss":           18, // all but the interactive reserve
		LaneInteractive: 16, // all but the RSS reserve
		"automatic":     14,
		"backlog":       7,
	} {
		used := map[string]int{}
		for admits(20, classes, lane, used) {
			used[lane]++
		}
		if used[lane] != want {
			t.Errorf("%s admitted %d, want %d", lane, used[lane], want)
		}
	}
	// A reserve is consumed by its own lane before it holds others back.
	if !admits(20, classes, "automatic", map[string]int{"rss": 4, LaneInteractive: 2, "automatic": 13}) {
		t.Error("automatic was denied the last free request")
	}
}

func TestRateLimitRegisterValidates(t *testing.T) {
	for name, config := range map[string]KeyConfig{
		"no key":              {Scope: Global},
		"scope":               {Key: "k"},
		"quota without lanes": {Key: "k", Scope: Global, Quotas: quota(1, time.Hour)},
		"interactive without reserve": {Key: "k", Scope: Global,
			Lanes: []Lane{{Name: LaneInteractive}, {Name: "background"}}},
		"no interactive": {Key: "k", Scope: Global, Lanes: []Lane{{Name: "background", Reserve: 0.5}}},
		"reserves": {Key: "k", Scope: Global,
			Lanes: []Lane{{Name: LaneInteractive, Reserve: 0.6}, {Name: "rss", Reserve: 0.6}}},
		"window":    {Key: "k", Scope: Global, Quotas: quota(1, time.Second), Lanes: lanes},
		"two weeks": {Key: "k", Scope: Global, Quotas: quota(1, 2*Week), Lanes: lanes},
		"limit":     {Key: "k", Scope: Global, Quotas: quota(0, time.Hour), Lanes: lanes},
	} {
		if config.validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// longWindows are the windows counted in day buckets.
var longWindows = map[string]time.Duration{"week": Week, "month": Month}

func TestRateLimitLongWindowBuckets(t *testing.T) {
	catalogs(t, func(t *testing.T, _ bool, open func() *Limiter) {
		limiter := open()
		for name, window := range longWindows {
			register(t, KeyConfig{Key: name, Scope: Global, Quotas: quota(4, window), Lanes: lanes}, limiter)
			// Day buckets relative to today, so that the database clock can
			// evaluate them too: one past the window, the oldest that still
			// counts, and yesterday's.
			today := time.Now().Truncate(Day)
			oldest := today.Add(-window)
			for _, seed := range []struct {
				start time.Time
				used  int
			}{{oldest.Add(-Day), 50}, {oldest, 1}, {today.Add(-Day), 2}} {
				if _, err := limiter.db.Exec(store.Bind(limiter.postgres,
					"INSERT INTO rate_limit_usage (key, quota, bucket_start, lane, used) VALUES (?, 'window', ?, 'background', ?)"),
					name, seed.start.Unix(), seed.used); err != nil {
					t.Fatal(err)
				}
			}
			if budget := denied(t, limiter, name, "background"); !budget.RetryAt.Equal(today.Add(Day)) {
				t.Fatalf("%s RetryAt = %s, want %s", name, budget.RetryAt, today.Add(Day))
			}
			deleted, err := limiter.Prune(t.Context(), time.Time{})
			if err != nil || deleted != 1 {
				t.Fatalf("%s Prune = %d, %v", name, deleted, err)
			}
			acquire(t, limiter, name, LaneInteractive)
			denied(t, limiter, name, LaneInteractive)
		}
	})
}

func TestRateLimitLongWindowRelease(t *testing.T) {
	for name, window := range longWindows {
		t.Run(name, func(t *testing.T) {
			db, err := store.Open(t.Context(), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			limiter := New(db.State.DB)
			start := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
			now := start
			limiter.Now = func() time.Time { return now }
			register(t, KeyConfig{Key: name, Scope: Global, Quotas: quota(2, window), Lanes: lanes}, limiter)
			acquire(t, limiter, name, LaneInteractive)
			now = start.Add(2 * Day)
			acquire(t, limiter, name, LaneInteractive)
			// The first request's day bucket leaves the window last.
			release := start.Truncate(Day).Add(window + Day)
			for _, now = range []time.Time{now, start.Add(window), release.Add(-time.Second)} {
				if budget := denied(t, limiter, name, LaneInteractive); !budget.RetryAt.Equal(release) {
					t.Fatalf("at %s: RetryAt = %s, want %s", now, budget.RetryAt, release)
				}
			}
			// Prune keeps a bucket that starts exactly one span ago.
			now = release
			if deleted, err := limiter.Prune(t.Context(), time.Time{}); err != nil || deleted != 0 {
				t.Fatalf("Prune = %d, %v", deleted, err)
			}
			acquire(t, limiter, name, LaneInteractive)
			denied(t, limiter, name, LaneInteractive)
		})
	}
}

// A per_node key on PostgreSQL keeps its usage in memory. Acquiring a short
// quota must not drop the buckets of a longer one.
func TestRateLimitSelectedQuotaKeepsLongUsage(t *testing.T) {
	catalogs(t, func(t *testing.T, _ bool, open func() *Limiter) {
		limiter := open()
		now := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
		limiter.Now = func() time.Time { return now }
		register(t, KeyConfig{Key: "mixed", Scope: PerNode, Lanes: []Lane{{Name: LaneInteractive, Reserve: 0.5}},
			Quotas: []Quota{{Name: "short", Limit: 5, Window: time.Minute}, {Name: "long", Limit: 1, Window: Month}}}, limiter)
		take := func(quota string) error {
			_, err := limiter.AcquireQuotas(t.Context(), "mixed", LaneInteractive, quota)
			return err
		}
		if err := take("long"); err != nil {
			t.Fatal(err)
		}
		now = now.Add(Week)
		if err := take("short"); err != nil {
			t.Fatal(err)
		}
		var budget *ErrBudget
		if err := take("long"); !errors.As(err, &budget) || budget.Quota != "long" {
			t.Fatalf("second long = %v", err)
		}
	})
}

func TestRateLimitResponseCooldown(t *testing.T) {
	date := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		status     int
		retryAfter string
		want       time.Duration
		cool       bool
	}{
		{429, "120", 2 * time.Minute, true},
		{503, date.Add(time.Hour).Format(http.TimeFormat), time.Hour, true},
		{429, "", time.Minute, true},
		{503, "soon", time.Minute, true},
		{429, "-5", time.Minute, true},
		{200, "30", 30 * time.Second, true},
		{429, "999999999999", 30 * Day, true},
		{500, "", 0, false},
		{200, "0", 0, false},
	} {
		response := &http.Response{StatusCode: test.status, Header: http.Header{}}
		response.Header.Set("Date", date.Format(http.TimeFormat))
		response.Header.Set("Retry-After", test.retryAfter)
		got, cool := ResponseCooldown(response, time.Minute)
		if got != test.want || cool != test.cool {
			t.Errorf("%d %q = %s, %v", test.status, test.retryAfter, got, cool)
		}
	}
}

func TestRateLimitSelectedAndCountOnlyQuotas(t *testing.T) {
	catalogs(t, func(t *testing.T, _ bool, open func() *Limiter) {
		limiter := open()
		config := KeyConfig{Key: "selected", Scope: Global, Lanes: []Lane{{Name: LaneInteractive, Reserve: 0.5}},
			Quotas: []Quota{
				{Name: "query", Window: time.Hour, CountOnly: true},
				{Name: "grab", Limit: 1, Window: time.Hour},
			}}
		register(t, config, limiter)
		take := func(quota string) error {
			_, err := limiter.AcquireQuotas(t.Context(), config.Key, LaneInteractive, quota)
			return err
		}
		for _, quota := range []string{"query", "query", "grab", "query"} {
			if err := take(quota); err != nil {
				t.Fatalf("%s: %v", quota, err)
			}
		}
		var budget *ErrBudget
		if err := take("grab"); !errors.As(err, &budget) || budget.Quota != "grab" {
			t.Fatalf("second grab = %v", err)
		}
		if err := take("missing"); err == nil {
			t.Fatal("an unknown quota was accepted")
		}
		// A limit set later sees what was counted before.
		config.Quotas[0] = Quota{Name: "query", Limit: 3, Window: time.Hour}
		register(t, config, limiter)
		if err := take("query"); !errors.As(err, &budget) || budget.Quota != "query" {
			t.Fatalf("query after setting a limit = %v", err)
		}
	})
}

// TestRateLimitAvailableAndUnlanedQuota covers Available (ACQ-068), a
// quota that lane reserves do not shape, a capped lane and DeleteKey.
func TestRateLimitAvailableAndUnlanedQuota(t *testing.T) {
	catalogs(t, func(t *testing.T, postgres bool, open func() *Limiter) {
		ctx := t.Context()
		limiter := open()
		register(t, KeyConfig{Key: "budget", Scope: Global, Quotas: []Quota{
			{Name: "query", Limit: 8, Window: time.Hour},
			{Name: "grab", Limit: 4, Window: time.Hour, IgnoreLanes: true},
		}, Lanes: []Lane{{Name: "grab"}, {Name: LaneInteractive, Reserve: 0.25}, {Name: "auto"}, {Name: "backlog", Cap: 0.5}}}, limiter)
		available := func(lane string, quotas ...string) (int, time.Time) {
			t.Helper()
			n, reset, err := limiter.Available(ctx, "budget", lane, quotas...)
			if err != nil {
				t.Fatal(err)
			}
			return n, reset
		}
		// Two of eight queries stay reserved for interactive use; backlog
		// may take half of the other six.
		for lane, want := range map[string]int{LaneInteractive: 8, "auto": 6, "backlog": 3} {
			if n, reset := available(lane, "query"); n != want || !reset.IsZero() {
				t.Errorf("%s: available %d (reset %v), want %d", lane, n, reset, want)
			}
		}
		for range 3 {
			if _, err := limiter.AcquireQuotas(ctx, "budget", "backlog", "query"); err != nil {
				t.Fatal(err)
			}
		}
		if n, reset := available("backlog", "query"); n != 0 || reset.IsZero() {
			t.Errorf("backlog after its share: %d, %v", n, reset)
		}
		if n, _ := available("auto", "query"); n != 3 {
			t.Errorf("auto after backlog: %d, want 3", n)
		}
		// The grab budget ignores the interactive reserve.
		for range 4 {
			if _, err := limiter.AcquireQuotas(ctx, "budget", "grab", "grab"); err != nil {
				t.Fatal(err)
			}
		}
		if n, _ := available("grab", "grab"); n != 0 {
			t.Errorf("grabs left %d, want 0", n)
		}
		if err := limiter.Cooldown(ctx, "budget", time.Hour, "test"); err != nil {
			t.Fatal(err)
		}
		if n, reset := available(LaneInteractive, "query"); n != 0 || reset.Before(time.Now().Add(50*time.Minute)) {
			t.Errorf("cooling key: %d, %v", n, reset)
		}

		if err := limiter.DeleteKey(ctx, "budget"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := limiter.Available(ctx, "budget", "auto"); !errors.Is(err, ErrUnknownKey) {
			t.Errorf("deleted key: %v", err)
		}
		db := limiter.db
		for _, table := range []string{"rate_limit_key", "rate_limit_usage"} {
			var n int
			if err := db.QueryRowContext(ctx, store.Bind(postgres, "SELECT count(*) FROM "+table+" WHERE key = ?"), "budget").Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 0 {
				t.Errorf("%s keeps %d rows of a deleted key", table, n)
			}
		}
	})
}

// TestRateLimitMetrics checks waits and denials by rate key (PLT-096).
func TestRateLimitMetrics(t *testing.T) {
	catalogs(t, func(t *testing.T, postgres bool, open func() *Limiter) {
		limiter := open()
		key := "metrics-sqlite"
		if postgres {
			key = "metrics-postgres"
		}
		// The slot is taken before the SQLite write, so the interval must
		// outlast a slow transaction for the second acquire to wait.
		register(t, KeyConfig{Key: key, Scope: Global, Interval: 2 * time.Second, Quotas: quota(2, time.Hour), Lanes: lanes}, limiter)
		acquire(t, limiter, key, LaneInteractive)
		acquire(t, limiter, key, LaneInteractive) // waits for the second slot
		denied(t, limiter, key, LaneInteractive)
		if got := seriestest.Value("bonnyread_ratelimit_waits_total", map[string]string{"key": key}); got != 1 {
			t.Errorf("waits = %v, want 1", got)
		}
		if got := seriestest.Value("bonnyread_ratelimit_wait_seconds_total", map[string]string{"key": key}); got <= 0 {
			t.Errorf("wait seconds = %v", got)
		}
		if got := seriestest.Value("bonnyread_ratelimit_denials_total", map[string]string{"key": key, "reason": "budget"}); got != 1 {
			t.Errorf("budget denials = %v, want 1", got)
		}
		// An unregistered key is an error, not a denial, and adds no series.
		if _, err := limiter.Acquire(t.Context(), key+"-unknown", LaneInteractive); err == nil {
			t.Fatal("an unknown key was accepted")
		}
		if got := seriestest.Value("bonnyread_ratelimit_denials_total", map[string]string{"key": key + "-unknown", "reason": "budget"}); got != 0 {
			t.Errorf("unknown key counted: %v", got)
		}
	})
}
