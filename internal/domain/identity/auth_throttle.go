package identity

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/loginthrottle"
)

// Login throttling of IAM-058. Counters are catalog rows, so every process
// sees the same values and they survive restarts.
//
// Decay: each key counts failures in a 15-minute window that starts at the
// key's first failure. When the window has ended and the key is not blocked,
// the next failure starts a new window at one. A full sign-in (a session is
// issued) clears the username and (IP, username) keys; the IP key only
// decays. Rows whose window and block have both ended are deleted by the
// hourly login_throttle_prune job.
const (
	throttleWindow        = 15 * time.Minute
	throttleUserThreshold = 5                // (IP, username) and username
	throttleFirstDelay    = time.Second      // after the fifth failure, doubling
	throttleMaxDelay      = 15 * time.Minute // cap of the exponential delay
	throttleIPThreshold   = 30
	throttleIPBlock       = 15 * time.Minute
	suspiciousNameWeight  = 3
)

// suspiciousNames are usernames that guessing attacks try first. A failure
// against one of them that is not an existing user counts three times.
var SuspiciousNames = map[string]bool{
	"admin": true, "administrator": true, "root": true, "test": true, "user": true, "guest": true,
	"sa": true, "sysadmin": true, "superuser": true, "support": true, "demo": true, "default": true,
	"operator": true, "manager": true, "owner": true, "info": true, "webmaster": true, "postgres": true,
	"mysql": true, "oracle": true, "ftp": true, "pi": true, "ubuntu": true, "bonnyread": true,
}

type ThrottleKey struct {
	id string
	ip bool
}

// throttleKeys returns the IP, username and (IP, username) keys. Keys are
// stored as SHA-256 hashes; the separator cannot occur in an address.
func ThrottleKeys(ip, username string) []ThrottleKey {
	folded := FoldUsername(username)
	return []ThrottleKey{
		{id: TokenHash("ip:" + ip), ip: true},
		usernameThrottleKey(username),
		{id: TokenHash("ipuser:" + ip + "\n" + folded)},
	}
}

func usernameThrottleKey(username string) ThrottleKey {
	return ThrottleKey{id: TokenHash("user:" + FoldUsername(username))}
}

func IpThrottleKeys(ip string) []ThrottleKey {
	return []ThrottleKey{{id: TokenHash("ip:" + ip), ip: true}}
}

// throttleRetry returns how long the caller must wait before the next
// credential check for any of keys, or zero.
func ThrottleRetry(ctx context.Context, client *ent.Client, keys []ThrottleKey, now time.Time) (time.Duration, error) {
	ids := make([]string, 0, len(keys))
	for _, key := range keys {
		ids = append(ids, key.id)
	}
	rows, err := client.LoginThrottle.Query().
		Where(loginthrottle.IDIn(ids...), loginthrottle.BlockedUntilGT(now)).All(ctx)
	if err != nil {
		return 0, err
	}
	var retry time.Duration
	for _, row := range rows {
		retry = max(retry, row.BlockedUntil.Sub(now))
	}
	return retry, nil
}

// throttleFail adds weight failures to every key in one transaction and sets
// the block that the new count reaches.
func ThrottleFail(ctx context.Context, client *ent.Client, keys []ThrottleKey, weight int, now time.Time) error {
	for _, key := range keys {
		row, err := client.LoginThrottle.Get(ctx, key.id)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		failures, start := weight, now
		var blocked *time.Time
		if row != nil {
			stillBlocked := row.BlockedUntil != nil && row.BlockedUntil.After(now)
			if now.Before(row.WindowStart.Add(throttleWindow)) || stillBlocked {
				failures, start, blocked = row.Failures+weight, row.WindowStart, row.BlockedUntil
			}
		}
		if until, ok := throttleBlock(key, failures, now); ok && (blocked == nil || until.After(*blocked)) {
			blocked = &until
		}
		if row == nil {
			err = client.LoginThrottle.Create().SetID(key.id).SetFailures(failures).SetWindowStart(start).
				SetNillableBlockedUntil(blocked).Exec(ctx)
		} else {
			update := client.LoginThrottle.UpdateOne(row).SetFailures(failures).SetWindowStart(start)
			if blocked == nil {
				update.ClearBlockedUntil()
			} else {
				update.SetBlockedUntil(*blocked)
			}
			err = update.Exec(ctx)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// throttleBlock applies the IAM-058 table to a failure count.
func throttleBlock(key ThrottleKey, failures int, now time.Time) (time.Time, bool) {
	if key.ip {
		return now.Add(throttleIPBlock), failures >= throttleIPThreshold
	}
	if failures < throttleUserThreshold {
		return time.Time{}, false
	}
	delay := throttleMaxDelay
	if shift := failures - throttleUserThreshold; shift < 20 {
		delay = min(throttleFirstDelay<<shift, throttleMaxDelay)
	}
	return now.Add(delay), true
}

// throttleClear forgets the username keys after a full sign-in.
func ThrottleClear(ctx context.Context, client *ent.Client, keys []ThrottleKey) error {
	ids := []string{}
	for _, key := range keys {
		if !key.ip {
			ids = append(ids, key.id)
		}
	}
	_, err := client.LoginThrottle.Delete().Where(loginthrottle.IDIn(ids...)).Exec(ctx)
	return err
}

// ThrottleCodeCheck applies the sign-in limiter to TOTP and recovery code
// checks by the signed-in caller (IAM-058).
func (app *Service) ThrottleCodeCheck(ctx context.Context) error {
	meta := app.metadata(ctx)
	retry, err := ThrottleRetry(ctx, app.store.Catalog, ThrottleKeys(meta.IP, meta.Principal.Username), app.now().UTC())
	if err != nil || retry <= 0 {
		return err
	}
	return Throttled(retry)
}

// CodeCheckFailed counts a rejected TOTP or recovery code of the caller.
func (app *Service) CodeCheckFailed(ctx context.Context) error {
	meta := app.metadata(ctx)
	return app.store.Transact(ctx, func(tx *store.Tx) error {
		return ThrottleFail(ctx, tx.Catalog, ThrottleKeys(meta.IP, meta.Principal.Username), 1, app.now().UTC())
	})
}

// pruneLoginThrottles deletes rows whose window and block have both ended.
func (app *Service) PruneLoginThrottles(ctx context.Context, now time.Time) (int, error) {
	now = now.UTC()
	return app.store.Catalog.LoginThrottle.Delete().Where(
		loginthrottle.WindowStartLT(now.Add(-throttleWindow)),
		loginthrottle.Or(loginthrottle.BlockedUntilIsNil(), loginthrottle.BlockedUntilLTE(now)),
	).Exec(ctx)
}

type loginThrottlePruneArgs struct{}

func (loginThrottlePruneArgs) Kind() string { return "login_throttle_prune" }

type loginThrottlePruneWorker struct {
	river.WorkerDefaults[loginThrottlePruneArgs]
	app *Service
}

func (w *loginThrottlePruneWorker) Work(ctx context.Context, _ *river.Job[loginThrottlePruneArgs]) error {
	deleted, err := w.app.PruneLoginThrottles(ctx, w.app.now())
	if err == nil && deleted > 0 {
		slog.DebugContext(ctx, "Pruned login throttle counters", "deleted", deleted)
	}
	return err
}

// Module contributes the identity jobs in scheduler registration order.
type Module struct {
	audit       *AuditModule
	credentials *Service
}

func NewModule(transact AuditTransaction, retention int, credentials *Service) *Module {
	return &Module{audit: NewAuditModule(transact, retention), credentials: credentials}
}

func (m *Module) Name() string { return "identity" }

func (m *Module) Register(r *registry.Registrar) error {
	kind := LoginThrottleScheduleKind()
	return errors.Join(m.audit.Register(r), registry.Job(r, &loginThrottlePruneWorker{app: m.credentials}, registry.JobOptions{Schedule: &kind}))
}

func LoginThrottleScheduleKind() schedule.Kind {
	return schedule.Kind{Name: loginThrottlePruneArgs{}.Kind(), Priority: schedule.PriorityBackground}
}

func LoginThrottleSchedule() schedule.Def {
	return schedule.Def{Key: "system:login_throttle.prune", Kind: loginThrottlePruneArgs{}.Kind(), SpecKind: schedule.Interval, Spec: time.Hour.String(), Overlap: schedule.Skip}
}
