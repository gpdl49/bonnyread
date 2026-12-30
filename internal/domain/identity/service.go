package identity

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// Service manages credentials, sessions, users and scope assignments.
type Service struct {
	passwordHash      passwordHasher
	store             *store.Store
	auditTransact     AuditTransaction
	metadata          func(context.Context) AuditMeta
	now               func() time.Time
	loopbackOnly      func() bool
	closeSessions     func(context.Context, []string)
	breachedOnlineURL string
	permissions       permissionCache
}

// ServiceInputs supply request and listener facts and the effects of a committed change.
type ServiceInputs struct {
	PasswordHash  PasswordHashConfig
	Metadata      func(context.Context) AuditMeta
	Now           func() time.Time
	LoopbackOnly  func() bool
	CloseSessions func(context.Context, []string)
}

func NewService(db *store.Store, transact AuditTransaction, inputs ServiceInputs) *Service {
	return &Service{
		passwordHash: newPasswordHasher(inputs.PasswordHash),
		store:        db, auditTransact: transact, metadata: inputs.Metadata, now: inputs.Now,
		loopbackOnly: inputs.LoopbackOnly, closeSessions: inputs.CloseSessions,
	}
}

// Problem carries the stable result of a refused identity operation.
type Problem struct {
	Status int
	Code   string
	Detail string
}

func (e *Problem) Error() string { return e.Code }

func problem(status int, code, detail string) error {
	return &Problem{Status: status, Code: code, Detail: detail}
}

// ThrottleError carries the minimum retry delay for a refused credential check.
type ThrottleError struct{ Retry time.Duration }

func (*ThrottleError) Error() string { return "login_throttled" }

func Throttled(retry time.Duration) error {
	return &ThrottleError{Retry: max(retry, time.Second)}
}

const (
	LoginStepTOTP      = "totp"
	LoginStepEnrolTOTP = "enrol-totp"
)

// LoginSession is the result of a sign-in step. A TOTP challenge carries no token.
type LoginSession struct {
	Token     string
	ExpiresAt time.Time
	Step      string
	Challenge string
}

// Clock returns the currently configured clock for lifecycle hooks.
func (app *Service) Clock() func() time.Time { return app.now }

// Now returns the clock shared by identity and the app's other services.
func (app *Service) Now() time.Time { return app.now() }

// SetClockForTest replaces this fixture's clock before sign-in work begins.
func (app *Service) SetClockForTest(clock func() time.Time) { app.now = clock }

// SetBreachedURLForTest points this fixture at its local breached-password verifier.
func (app *Service) SetBreachedURLForTest(url string) { app.breachedOnlineURL = url }
