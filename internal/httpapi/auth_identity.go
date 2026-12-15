package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// IdentityBackend serves TOTP, API keys, users, role changes and the audit log after
// contract validation and authorisation. The request principal and audit
// metadata are available through RequestMetaFrom. Backends focused on other
// API areas can omit it.
type IdentityBackend interface {
	GetPrincipal(context.Context) (gen.Principal, error)
	StartTOTPEnrolment(context.Context) (gen.TotpEnrolment, error)
	ConfirmTOTPEnrolment(ctx context.Context, code string) ([]string, error)
	DisableTOTP(ctx context.Context, code, recoveryCode string) error
	RegenerateRecoveryCodes(ctx context.Context, code string) ([]string, error)
	ListAPIKeys(context.Context) ([]gen.ApiKey, error)
	CreateAPIKey(context.Context, gen.ApiKeyInput) (gen.ApiKeyCreated, error)
	RevokeAPIKey(ctx context.Context, id string) error
	SetUserRole(ctx context.Context, userID string, role gen.Role) (gen.UserSummary, error)
	ListUsers(context.Context) ([]gen.User, error)
	CreateUser(context.Context, gen.UserInput) (gen.User, error)
	DisableUser(ctx context.Context, userID string) (gen.User, error)
	EnableUser(ctx context.Context, userID string) (gen.User, error)
	SetUserPassword(ctx context.Context, userID, password string) error
	ChangePassword(ctx context.Context, current, replacement string) error
	// ThrottleCodeCheck returns a Throttled error while the signed-in caller
	// may not attempt another TOTP or recovery code check (IAM-058), and
	// CodeCheckFailed counts a rejected code.
	ThrottleCodeCheck(context.Context) error
	CodeCheckFailed(context.Context) error
	ListAuditEvents(context.Context, gen.ListAuditEventsParams) (gen.AuditEvents, error)
	// AuditDenied records a request the authoriser refused (IAM-091).
	AuditDenied(ctx context.Context, operation, permission string) error
}

func (s *server) identity() (IdentityBackend, error) {
	backend, ok := s.backend.(IdentityBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not support identity management."}
	}
	return backend, nil
}

func (s *server) GetPrincipal(ctx context.Context, _ gen.GetPrincipalRequestObject) (gen.GetPrincipalResponseObject, error) {
	backend, err := s.identity()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetPrincipal(ctx)
	return gen.GetPrincipal200JSONResponse(body), err
}

func (s *server) StartTotpEnrolment(ctx context.Context, _ gen.StartTotpEnrolmentRequestObject) (gen.StartTotpEnrolmentResponseObject, error) {
	backend, err := s.identity()
	if err != nil {
		return nil, err
	}
	body, err := backend.StartTOTPEnrolment(ctx)
	return gen.StartTotpEnrolment201JSONResponse(body), err
}

func (s *server) ConfirmTotpEnrolment(ctx context.Context, req gen.ConfirmTotpEnrolmentRequestObject) (gen.ConfirmTotpEnrolmentResponseObject, error) {
	backend, err := s.identity()
	if err != nil {
		return nil, err
	}
	var codes []string
	err = s.codeCheck(ctx, backend, func(ctx context.Context) (err error) {
		codes, err = backend.ConfirmTOTPEnrolment(ctx, deref(req.Body.Code))
		return err
	})
	return gen.ConfirmTotpEnrolment200JSONResponse{RecoveryCodes: codes}, err
}

func (s *server) DisableTotp(ctx context.Context, req gen.DisableTotpRequestObject) (gen.DisableTotpResponseObject, error) {
	backend, err := s.identity()
	if err != nil {
		return nil, err
	}
	code, recovery := deref(req.Body.Code), deref(req.Body.RecoveryCode)
	if (code == "") == (recovery == "") {
		return nil, &Problem{Status: 400, Code: "validation_failed", Detail: "Send either a code or a recovery code."}
	}
	if err := s.codeCheck(ctx, backend, func(ctx context.Context) error {
		return backend.DisableTOTP(ctx, code, recovery)
	}); err != nil {
		return nil, err
	}
	return gen.DisableTotp204Response{}, nil
}

func (s *server) RegenerateRecoveryCodes(ctx context.Context, req gen.RegenerateRecoveryCodesRequestObject) (gen.RegenerateRecoveryCodesResponseObject, error) {
	backend, err := s.identity()
	if err != nil {
		return nil, err
	}
	var codes []string
	err = s.codeCheck(ctx, backend, func(ctx context.Context) (err error) {
		codes, err = backend.RegenerateRecoveryCodes(ctx, deref(req.Body.Code))
		return err
	})
	return gen.RegenerateRecoveryCodes200JSONResponse{RecoveryCodes: codes}, err
}

func (s *server) ListApiKeys(ctx context.Context, _ gen.ListApiKeysRequestObject) (gen.ListApiKeysResponseObject, error) {
	backend, err := s.identity()
	if err != nil {
		return nil, err
	}
	keys, err := backend.ListAPIKeys(ctx)
	return gen.ListApiKeys200JSONResponse{Items: keys}, err
}

func (s *server) CreateApiKey(ctx context.Context, req gen.CreateApiKeyRequestObject) (gen.CreateApiKeyResponseObject, error) {
	backend, err := s.identity()
	if err != nil {
		return nil, err
	}
	body, err := backend.CreateAPIKey(ctx, *req.Body)
	return gen.CreateApiKey201JSONResponse(body), err
}

func (s *server) RevokeApiKey(ctx context.Context, req gen.RevokeApiKeyRequestObject) (gen.RevokeApiKeyResponseObject, error) {
	backend, err := s.identity()
	if err != nil {
		return nil, err
	}
	if err := backend.RevokeAPIKey(ctx, req.KeyId); err != nil {
		return nil, err
	}
	// Event streams using the key end at their next heartbeat (IAM-056).
	return gen.RevokeApiKey204Response{}, nil
}

func (s *server) SetUserRole(ctx context.Context, req gen.SetUserRoleRequestObject) (gen.SetUserRoleResponseObject, error) {
	backend, err := s.identity()
	if err != nil {
		return nil, err
	}
	body, err := backend.SetUserRole(s.withStreamCloser(ctx), req.UserId.String(), req.Body.Role)
	return gen.SetUserRole200JSONResponse(body), err
}

func (s *server) ListAuditEvents(ctx context.Context, req gen.ListAuditEventsRequestObject) (gen.ListAuditEventsResponseObject, error) {
	backend, err := s.identity()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListAuditEvents(ctx, req.Params)
	return gen.ListAuditEvents200JSONResponse(body), err
}

// Throttled is the error a backend returns while login throttling (IAM-058)
// refuses a credential check. It is answered with 429 login_throttled and a
// Retry-After header rounded up to whole seconds.
func Throttled(retry time.Duration) error { return &throttledError{retry: max(retry, time.Second)} }

type throttledError struct{ retry time.Duration }

func (e *throttledError) Error() string { return "login_throttled" }
