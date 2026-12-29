package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

// setupCookie carries a claimed setup secret from POST /setup/claim to
// POST /setup/complete (API-100). It is scoped to the setup operations.
const setupCookie = "bonnyread_setup"

type setupTokenKey struct{}

// SetupBackend serves the headless first-Owner setup URL (API-100). Both
// operations return 404 once an Owner exists.
type SetupBackend interface {
	// ClaimSetup consumes a bootstrap secret and returns the setup token
	// that authorises CompleteSetup until expires.
	ClaimSetup(ctx context.Context, secret string) (token string, expires time.Time, err error)
	// CompleteSetup creates the first Owner and signs it in.
	CompleteSetup(ctx context.Context, token, username, password string) (identity.LoginSession, error)
}

// PairingBackend serves remote device pairing (API-099).
type PairingBackend interface {
	CreatePairingSecret(ctx context.Context, input gen.PairingSecretInput) (gen.PairingSecret, error)
	// ClaimPairing returns the device bearer for a valid secret or code.
	ClaimPairing(ctx context.Context, input gen.PairingClaim) (string, error)
}

func (s *server) setup() (SetupBackend, error) {
	backend, ok := s.backend.(SetupBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotFound, Code: "not_found", Detail: "Owner setup is unavailable."}
	}
	return backend, nil
}

func (s *server) pairing() (PairingBackend, error) {
	backend, ok := s.backend.(PairingBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not support device pairing."}
	}
	return backend, nil
}

func (s *server) ClaimSetup(ctx context.Context, req gen.ClaimSetupRequestObject) (gen.ClaimSetupResponseObject, error) {
	backend, err := s.setup()
	if err != nil {
		return nil, err
	}
	token, expires, err := backend.ClaimSetup(ctx, deref(req.Body.Secret))
	if err != nil {
		return nil, err
	}
	cookie := &http.Cookie{
		Name: setupCookie, Value: token, Path: mountPath(ctx) + "/api/v1/setup/", Expires: expires.UTC(),
		HttpOnly: true, Secure: s.secureCookies(ctx), SameSite: http.SameSiteStrictMode,
	}
	if token == "" || !cookie.Expires.After(time.Now()) || cookie.Valid() != nil {
		return nil, errors.New("backend returned an invalid setup token")
	}
	value := cookie.String()
	return gen.ClaimSetup204Response{Headers: gen.ClaimSetup204ResponseHeaders{SetCookie: &value}}, nil
}

func (s *server) CompleteSetup(ctx context.Context, req gen.CompleteSetupRequestObject) (gen.CompleteSetupResponseObject, error) {
	backend, err := s.setup()
	if err != nil {
		return nil, err
	}
	token, _ := ctx.Value(setupTokenKey{}).(string)
	if token == "" {
		return nil, &Problem{Status: 401, Code: "invalid_credentials", Detail: "Open the setup link again."}
	}
	session, err := backend.CompleteSetup(ctx, token, req.Body.Username, deref(req.Body.Password))
	if err != nil {
		return nil, err
	}
	value, err := s.sessionCookie(ctx, session)
	if err != nil {
		return nil, err
	}
	body := gen.SetupCompleted{TotpEnrolmentRequired: session.Step == identity.LoginStepEnrolTOTP}
	return gen.CompleteSetup200JSONResponse{Body: body, Headers: gen.CompleteSetup200ResponseHeaders{SetCookie: &value}}, nil
}

func (s *server) expiredSetupCookie(ctx context.Context) string {
	return (&http.Cookie{
		Name: setupCookie, Path: mountPath(ctx) + "/api/v1/setup/", MaxAge: -1, Expires: time.Unix(0, 0).UTC(),
		HttpOnly: true, Secure: s.secureCookies(ctx), SameSite: http.SameSiteStrictMode,
	}).String()
}

// setupCookieWriter clears the setup cookie once setup completes or the
// token is refused or no longer needed. A validation error (for example a
// weak password) keeps it, so the user can correct the form.
type setupCookieWriter struct {
	http.ResponseWriter
	value string
}

func (w setupCookieWriter) WriteHeader(status int) {
	if status < 300 || status == http.StatusUnauthorized || status == http.StatusNotFound {
		w.Header().Add("Set-Cookie", w.value)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (s *server) CreatePairingSecret(ctx context.Context, req gen.CreatePairingSecretRequestObject) (gen.CreatePairingSecretResponseObject, error) {
	backend, err := s.pairing()
	if err != nil {
		return nil, err
	}
	body, err := backend.CreatePairingSecret(ctx, *req.Body)
	return gen.CreatePairingSecret201JSONResponse(body), err
}

func (s *server) ClaimPairing(ctx context.Context, req gen.ClaimPairingRequestObject) (gen.ClaimPairingResponseObject, error) {
	backend, err := s.pairing()
	if err != nil {
		return nil, err
	}
	if (req.Body.Secret == nil) == (req.Body.Code == nil) {
		return nil, &Problem{Status: 422, Code: "validation_failed", Detail: "Send either a secret or an entry code."}
	}
	credential, err := backend.ClaimPairing(ctx, *req.Body)
	if err != nil {
		return nil, err
	}
	return gen.ClaimPairing200JSONResponse{DeviceCredential: credential}, nil
}
