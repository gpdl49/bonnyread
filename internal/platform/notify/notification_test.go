package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/healthissue"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationdelivery"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func openNotificationStore(t *testing.T, dir string, options Options) (*store.Store, *Service, func()) {
	t.Helper()
	return openNotificationStoreConfigured(t, dir, options, store.DatabaseConfig{})
}

func openNotificationStoreConfigured(t *testing.T, dir string, options Options, database store.DatabaseConfig) (*store.Store, *Service, func()) {
	t.Helper()
	db, err := store.OpenConfigured(t.Context(), dir, database, store.BackupOptions{})
	requireOK(t, err)
	service := New(db, options)
	workers := river.NewWorkers()
	service.RegisterWorkers(workers)
	requireOK(t, db.ConfigureQueue(workers, Queue, ScriptQueue))
	db.OnPublish = service.OnPublish
	var ended bool
	close := func() {
		if ended {
			return
		}
		ended = true
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		requireOK(t, db.Queue.Stop(ctx))
		service.Close()
		requireOK(t, db.Close())
	}
	t.Cleanup(close)
	return db, service, close
}

func await(t *testing.T, condition func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		if condition() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("condition did not become true")
}

func createWebhook(t *testing.T, db *store.Store, id, endpoint, secret string, patterns ...string) {
	t.Helper()
	requireOK(t, db.Catalog.NotificationTarget.Create().SetID(id).SetName(id).
		SetImpl(notificationtarget.ImplWebhook).SetUrls([]string{endpoint}).SetScriptArgs([]string{}).SetSigningSecret(secret).Exec(t.Context()))
	for _, pattern := range patterns {
		requireOK(t, db.Catalog.NotificationSubscription.Create().SetTargetID(id).SetEventPattern(pattern).SetFilter(contract.Filter{}).Exec(t.Context()))
	}
}

func movieSource() contract.Source {
	return contract.Source{
		Actor:   contract.Actor{Type: "user", ID: "fixture"},
		Subject: contract.Subject{Kind: "movie", ID: "42", Slot: "1080p"},
		Data:    json.RawMessage(`{"downloadId":"fixture","targets":[{"itemId":"42","slot":"1080p"}]}`),
	}
}

func TestNotificationWebhookRetryAndRestart(t *testing.T) {
	const secret = "synthetic-signed-notifications-key"
	type received struct {
		delivery  string
		signature string
		kind      string
		body      []byte
	}
	requests := make(chan received, 8)
	var count atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Error("invalid webhook request", err)
		}
		requests <- received{r.Header.Get("X-Bonnyread-Delivery"), r.Header.Get("X-Bonnyread-Signature"), r.Header.Get("X-Bonnyread-Event"), body}
		if count.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, secret) // A receiver may reflect a secret.
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	ctx := t.Context()
	dir := t.TempDir()
	options := Options{Instance: contract.Instance{Name: "local", URL: "http://localhost"}}
	var database store.DatabaseConfig
	if os.Getenv("BONNYREAD_TEST_POSTGRES_DSN") != "" {
		database = store.PostgreSQL(storetest.PostgresDSN(t))
	}
	db, _, stop := openNotificationStoreConfigured(t, dir, options, database)
	createWebhook(t, db, "fixture", receiver.URL, secret, "file.*", contract.FileImported)

	// A rolled back publisher must leave neither an SSE event nor a route job.
	rollback := errors.New("rollback the import transaction")
	err := db.Transact(ctx, func(tx *store.Tx) error {
		if err := tx.Publish(ctx, "notifications", contract.FileImported, movieSource()); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("publish returned %v", err)
	}
	if jobs, err := db.Queue.JobList(ctx, river.NewJobListParams().Kinds((routeArgs{}).Kind())); err != nil || len(jobs.Jobs) != 0 {
		t.Fatalf("rollback left a route job: %v (%v)", jobs, err)
	}
	requireOK(t, db.Transact(ctx, func(tx *store.Tx) error {
		return tx.Publish(ctx, "notifications", contract.FileImported, movieSource())
	}))
	if count.Load() != 0 {
		t.Fatal("publisher sent HTTP before River started")
	}
	requireOK(t, db.Queue.Start(ctx))
	var jobID int64
	var args deliverArgs
	await(t, func() bool {
		jobs, err := db.Queue.JobList(ctx, river.NewJobListParams().Kinds((deliverArgs{}).Kind()))
		requireOK(t, err)
		if len(jobs.Jobs) != 1 || jobs.Jobs[0].State != rivertype.JobStateScheduled {
			return false
		}
		job := jobs.Jobs[0]
		if delay := time.Until(job.ScheduledAt); delay < 50*time.Second || delay > 61*time.Second {
			t.Fatalf("first backoff = %s, want about one minute", delay)
		}
		jobID = job.ID
		requireOK(t, json.Unmarshal(job.EncodedArgs, &args))
		return true
	})
	first, err := db.Catalog.NotificationDelivery.Query().Only(ctx)
	requireOK(t, err)
	if first.Attempt != 1 || first.Status != notificationdelivery.StatusRetrying || first.HTTPStatus == nil ||
		*first.HTTPStatus != http.StatusInternalServerError || strings.Contains(first.Error+first.Output, secret) {
		t.Fatalf("first delivery = %v", first)
	}
	stop()

	// Reopen the same database. Advance the target clock past the persisted
	// backoff and make River's scheduled retry runnable without a one-minute sleep.
	db, restarted, stop := openNotificationStoreConfigured(t, dir, options, database)
	restarted.now = func() time.Time { return time.Now().Add(61 * time.Second) }
	_, err = db.Queue.JobRetry(ctx, jobID)
	requireOK(t, err)
	requireOK(t, db.Queue.Start(ctx))
	await(t, func() bool {
		row, err := db.Catalog.NotificationDelivery.Query().Only(ctx)
		requireOK(t, err)
		return row.Status == notificationdelivery.StatusSent && row.Attempt == 2
	})
	stop()

	a, b := <-requests, <-requests
	if a.delivery != first.DeliveryID || a.delivery != b.delivery || string(a.body) != string(b.body) || a.kind != contract.FileImported {
		t.Fatalf("delivery identity or payload changed between retries: %#v %#v", a, b)
	}
	for _, request := range []received{a, b} {
		timestamp, signature, ok := strings.Cut(request.signature, ",v1=")
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = io.WriteString(mac, strings.TrimPrefix(timestamp, "t=")+".")
		_, _ = mac.Write(request.body)
		if !ok || signature != hex.EncodeToString(mac.Sum(nil)) {
			t.Fatal("webhook signature did not verify")
		}
	}
	var envelope contract.Envelope
	requireOK(t, json.Unmarshal(a.body, &envelope))
	if envelope.SpecVersion != contract.Version || len(envelope.ID) != 26 || envelope.Subject != movieSource().Subject ||
		envelope.Actor != movieSource().Actor || envelope.Instance != options.Instance {
		t.Fatalf("unexpected envelope: %+v", envelope)
	}

	db, _, _ = openNotificationStoreConfigured(t, dir, options, database)
	route, err := db.Queue.Insert(ctx, args.Route, &river.InsertOpts{Queue: Queue})
	requireOK(t, err)
	replay, err := db.Queue.Insert(ctx, args, &river.InsertOpts{Queue: Queue})
	requireOK(t, err)
	requireOK(t, db.Queue.Start(ctx))
	await(t, func() bool {
		for _, id := range []int64{route.Job.ID, replay.Job.ID} {
			row, err := db.Queue.JobGet(ctx, id)
			requireOK(t, err)
			if row.State != rivertype.JobStateCompleted {
				return false
			}
		}
		return true
	})
	if count.Load() != 2 {
		t.Fatalf("receiver got %d requests after replaying the route and delivery", count.Load())
	}
}

func TestNotificationExpiredDeliveryRaisesBackoffIssue(t *testing.T) {
	var sends atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sends.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()
	ctx := t.Context()
	db, service, _ := openNotificationStore(t, t.TempDir(), Options{})
	createWebhook(t, db, "webhook", receiver.URL, "", contract.FileImported)
	source := movieSource()
	old := contract.NewEnvelope(contract.FileImported, service.Instance, source, time.Now().Add(-maxAge-time.Minute))
	requireOK(t, db.Transact(ctx, func(tx *store.Tx) error {
		target, err := getTarget(ctx, tx.Catalog, "webhook")
		if err != nil {
			return err
		}
		// The delivery was routed before its deadline. Exercise the worker
		// that picks it up after its retry window has expired.
		return service.enqueue(ctx, tx, target, routeArgs{Event: old, Source: source})
	}))
	requireOK(t, db.Queue.Start(ctx))
	await(t, func() bool {
		row, err := db.Catalog.NotificationDelivery.Query().Only(ctx)
		return err == nil && row.Status == notificationdelivery.StatusDropped && row.Error == "delivery_expired"
	})
	issues, err := db.Catalog.HealthIssue.Query().Where(healthissue.ResolvedAtIsNil()).All(ctx)
	requireOK(t, err)
	if len(issues) != 1 || issues[0].Code != "platform.target_backoff" || issues[0].Subject != "webhook" || sends.Load() != 0 {
		t.Fatalf("expired delivery: issues = %+v, sends = %d", issues, sends.Load())
	}
	requireOK(t, db.Transact(ctx, func(tx *store.Tx) error {
		return tx.Publish(ctx, "notifications", contract.FileImported, source)
	}))
	await(t, func() bool {
		issues, err := db.Catalog.HealthIssue.Query().Where(healthissue.ResolvedAtIsNil()).Count(ctx)
		requireOK(t, err)
		return issues == 0 && sends.Load() == 1
	})
}

func TestNotificationGoneRaisesHealthAndRoutesTransitions(t *testing.T) {
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGone)
	}))
	defer receiver.Close()
	var events atomic.Int32
	healthReceiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Bonnyread-Event") == contract.HealthFailed || r.Header.Get("X-Bonnyread-Event") == contract.HealthRestored {
			events.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer healthReceiver.Close()
	ctx := t.Context()
	db, service, _ := openNotificationStore(t, t.TempDir(), Options{})
	createWebhook(t, db, "gone", receiver.URL, "", "file.*", "health.*")
	createWebhook(t, db, "health", healthReceiver.URL, "", "health.*")
	requireOK(t, db.Transact(ctx, func(tx *store.Tx) error {
		return tx.Publish(ctx, "notifications", contract.FileImported, movieSource())
	}))
	requireOK(t, db.Queue.Start(ctx))
	await(t, func() bool { return events.Load() == 1 })
	target, err := db.Catalog.NotificationTarget.Get(ctx, "gone")
	requireOK(t, err)
	if target.Enabled || target.LastError != "receiver_gone" {
		t.Fatalf("410 did not disable the target: %v", target)
	}
	issue, err := db.Catalog.HealthIssue.Query().Only(ctx)
	requireOK(t, err)
	if issue.Code != "platform.notification_target_gone" || issue.Subject != "gone" {
		t.Fatalf("unexpected health issue: %v", issue)
	}
	requireOK(t, db.Transact(ctx, func(tx *store.Tx) error {
		return service.ClearIssue(ctx, tx, "gone")
	}))
	await(t, func() bool { return events.Load() == 2 })
}

func TestNotificationAlertmanagerLifecycle(t *testing.T) {
	ctx := t.Context()
	db, service, _ := openNotificationStore(t, t.TempDir(), Options{NodeID: "node"})
	var batch = make(chan []alert, 4)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/prefix/api/v2/alerts" || r.Method != "POST" {
			t.Errorf("unexpected Alertmanager request: %s %s", r.Method, r.URL.Path)
		}
		var alerts []alert
		if err := json.NewDecoder(r.Body).Decode(&alerts); err != nil {
			t.Error(err)
		}
		batch <- alerts
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()
	target, err := db.Catalog.NotificationTarget.Create().SetID("alerts").SetName("Alerts").
		SetImpl(notificationtarget.ImplAlertmanager).SetUrls([]string{receiver.URL + "/prefix"}).SetScriptArgs([]string{}).Save(ctx)
	requireOK(t, err)
	now := time.Now().UTC()
	service.now = func() time.Time { return now }
	requireOK(t, db.Transact(ctx, func(tx *store.Tx) error {
		_, err := health.Apply(ctx, tx, "disk", "node-a", []health.Issue{
			{Code: "space.low", Subject: "library", Severity: health.SeverityWarning},
			{Code: "space.notice", Subject: "library", Severity: health.SeverityInfo},
		}, now.Add(-time.Hour))
		return err
	}))
	for _, resolved := range []bool{false, true} {
		if resolved {
			requireOK(t, db.Transact(ctx, func(tx *store.Tx) error {
				_, err := health.Apply(ctx, tx, "disk", "node-a", nil, now.Add(-time.Minute))
				return err
			}))
		}
		result, err := service.sendAlerts(ctx, target, false)
		requireOK(t, err)
		alerts := <-batch
		wantEnd := now.Add(4 * time.Minute)
		if resolved {
			wantEnd = now
		}
		if result.status != notificationdelivery.StatusSent || len(alerts) != 1 || !alerts[0].EndsAt.Equal(wantEnd) ||
			alerts[0].Labels["instance"] != "node-a" || alerts[0].Labels["alertname"] != "space.low" ||
			alerts[0].Annotations["docs_url"] == "" {
			t.Fatalf("Alertmanager delivery resolved=%v: %v (%+v)", resolved, result, alerts)
		}
	}
	// Exercise the scheduled job, including its River terminal-failure query.
	job, err := db.Queue.Insert(ctx, alertsArgs{}, &river.InsertOpts{Queue: Queue})
	requireOK(t, err)
	requireOK(t, db.Queue.Start(ctx))
	await(t, func() bool {
		row, err := db.Queue.JobGet(ctx, job.Job.ID)
		requireOK(t, err)
		if len(row.Errors) > 0 {
			t.Fatalf("alerts tick failed: %+v", row.Errors)
		}
		return row.State == rivertype.JobStateCompleted
	})
}
