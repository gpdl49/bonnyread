// Package notify routes transactionally published events to durable connections.
package notify

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

const (
	Queue       = "notifications"
	ScriptQueue = "script"
	maxAge      = 6 * time.Hour
	healthCheck = "notification.target:"
)

type Options struct {
	Instance       contract.Instance
	NodeID         string
	AllowScripts   bool
	OutboundClient func() *httpx.Client
	Scrub          func(string) string
	CanReceive     func(context.Context, *ent.Client, string, contract.EventType, contract.Source) (bool, error)
	// OnDiscard publishes the event of a discarded job, by job kind. It runs
	// once for each job, in the transaction that records the job as published.
	OnDiscard map[string]func(context.Context, *store.Tx, *rivertype.JobRow) error
}

type Service struct {
	db *store.Store
	Options
	client         *httpx.Client
	transports     map[notificationtarget.Impl]transport
	transportError error
	now            func() time.Time
	// smtpRoots overrides the system roots for SMTP TLS in tests.
	smtpRoots *x509.CertPool
	// debounce overrides RefreshDebounce in tests.
	debounce time.Duration
	// Each River queue has one worker in the SQLite runtime. The test endpoint
	// can run concurrently, but the same target must be sent serially.
	locks [64]chan struct{}
}

func New(db *store.Store, options Options) *Service {
	factory := options.OutboundClient
	if factory == nil {
		factory = NewOutboundClient
	}
	transports, err := registerTransports()
	s := &Service{db: db, Options: options, client: factory(), now: time.Now, transports: transports, transportError: err}
	for i := range s.locks {
		s.locks[i] = make(chan struct{}, 1)
	}
	return s
}

func (s *Service) LockTarget(ctx context.Context, id string) (func(), error) {
	var hash uint32
	for _, char := range id {
		hash = hash*31 + uint32(char)
	}
	lock := s.locks[hash%uint32(len(s.locks))]
	select {
	case lock <- struct{}{}:
		return func() { <-lock }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Service) OnPublish(ctx context.Context, tx *store.Tx, row *ent.Event) error {
	if _, ok := lookupEvent(row.Type); !ok {
		return nil
	}
	var source contract.Source
	if row.Type == contract.HealthFailed || row.Type == contract.HealthRestored {
		var e health.Event
		if err := json.Unmarshal(row.Data, &e); err != nil {
			return err
		}
		source = contract.Source{
			Actor:   contract.Actor{Type: "system", ID: e.CheckID},
			Subject: contract.Subject{Kind: "health_issue", ID: e.ID},
			Data:    row.Data, Severity: string(e.Severity),
		}
		if target, ok := strings.CutPrefix(e.CheckID, healthCheck); ok {
			source.SuppressTarget = target
		}
		if e.CheckID == scriptCheckID {
			source.SuppressTarget = e.Subject
		}
	} else if err := json.Unmarshal(row.Data, &source); err != nil {
		return err
	}
	_, err := s.db.Queue.InsertTx(ctx, tx.SQL, routeArgs{
		Event:  contract.NewEnvelope(row.Type, s.Instance, source, row.CreatedAt),
		Source: source,
	}, &river.InsertOpts{Queue: Queue})
	return err
}

func (s *Service) targetIssue(ctx context.Context, tx *store.Tx, id, code string, now time.Time) error {
	var issues []health.Issue
	if code != "" {
		issues = []health.Issue{{Code: code, Severity: health.SeverityWarning, Subject: id}}
	}
	_, err := health.Apply(ctx, tx, healthCheck+id, "", issues, now)
	return err
}

func (s *Service) ClearIssue(ctx context.Context, tx *store.Tx, id string) error {
	return s.targetIssue(ctx, tx, id, "", s.now().UTC())
}

func (s *Service) testSource(target *ent.NotificationTarget, actor string) contract.Source {
	return contract.Source{
		Actor:   contract.Actor{Type: "user", ID: actor},
		Subject: contract.Subject{Kind: "notification_target", ID: target.ID},
		Data:    json.RawMessage(`{}`),
	}
}
