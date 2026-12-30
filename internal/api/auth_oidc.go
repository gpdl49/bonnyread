package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

// oidcCookie carries the signed PKCE verifier, state and nonce from the
// start of an OIDC sign-in to its callback (IAM-031). It is SameSite=Lax
// because the provider returns with a cross-site top-level navigation.
const oidcCookie = "bonnyread_oidc"

type oidcCookieKey struct{}

// OIDCStart is the redirect that begins an OIDC sign-in.
type OIDCStart struct {
	URL     string
	Cookie  string
	Expires time.Time
}

// OIDCBackend serves OIDC sign-in and provider administration (IAM-030–038).
type OIDCBackend interface {
	// EndSessionURL returns the RP-initiated logout URL for the session with
	// this cookie value, or "" when there is none (IAM-038).
	EndSessionURL(ctx context.Context, token string) string
	StartOIDC(ctx context.Context, slug string) (OIDCStart, error)
	// CompleteOIDC validates the callback against the state cookie and signs
	// the user in. Refusals are problems with codes no_role,
	// not_provisioned, disabled, invalid_credentials or provider_unavailable.
	CompleteOIDC(ctx context.Context, slug, cookie string, params gen.CompleteOidcSignInParams) (identity.LoginSession, error)
	ListOIDCProviders(ctx context.Context) (gen.OidcProviders, error)
	CreateOIDCProvider(ctx context.Context, input gen.OidcProviderInput) (gen.OidcProvider, error)
	ReplaceOIDCProvider(ctx context.Context, id string, input gen.OidcProviderInput) (gen.OidcProvider, error)
	DeleteOIDCProvider(ctx context.Context, id string) error
}

func (s *server) oidc() (OIDCBackend, error) {
	backend, ok := s.backend.(OIDCBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotFound, Code: "not_found", Detail: "OIDC sign-in is unavailable."}
	}
	return backend, nil
}

func (s *server) oidcCookiePath(ctx context.Context) string {
	return mountPath(ctx) + "/api/v1/auth/oidc/"
}

func (s *server) expiredOIDCCookie(ctx context.Context) string {
	return (&http.Cookie{
		Name: oidcCookie, Path: s.oidcCookiePath(ctx), MaxAge: -1, Expires: time.Unix(0, 0).UTC(),
		HttpOnly: true, Secure: s.secureCookies(ctx), SameSite: http.SameSiteLaxMode,
	}).String()
}

// oidcRedirect is a 302 that may set several cookies, which the generated
// response types cannot express.
type oidcRedirect struct {
	location string
	cookies  []string
}

func (r oidcRedirect) visit(w http.ResponseWriter) error {
	for _, cookie := range r.cookies {
		w.Header().Add("Set-Cookie", cookie)
	}
	w.Header().Set("Location", r.location)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(http.StatusFound)
	return nil
}

func (r oidcRedirect) VisitStartOidcSignInResponse(w http.ResponseWriter) error    { return r.visit(w) }
func (r oidcRedirect) VisitCompleteOidcSignInResponse(w http.ResponseWriter) error { return r.visit(w) }

func (s *server) StartOidcSignIn(ctx context.Context, req gen.StartOidcSignInRequestObject) (gen.StartOidcSignInResponseObject, error) {
	backend, err := s.oidc()
	if err != nil {
		return nil, err
	}
	var start OIDCStart
	if req.Params.Client != nil && *req.Params.Client == gen.StartOidcSignInParamsClientNative {
		// API-102: the app's redirect URI and S256 challenge.
		native, err := s.native()
		if err != nil {
			return nil, err
		}
		redirect, ok := nativeRedirect(deref(req.Params.Redirect))
		if !ok || !codeChallengePattern.MatchString(deref(req.Params.CodeChallenge)) {
			return nil, &Problem{Status: 422, Code: "validation_failed", Detail: "A native sign-in needs redirect bonnyread://auth or a loopback URI, and an S256 codeChallenge."}
		}
		start, err = native.StartNativeOIDC(ctx, req.Slug, redirect, *req.Params.CodeChallenge)
		if err != nil {
			return nil, err
		}
	} else {
		if req.Params.Redirect != nil || req.Params.CodeChallenge != nil {
			return nil, &Problem{Status: 422, Code: "validation_failed", Detail: "redirect and codeChallenge are sent only with client native."}
		}
		if start, err = backend.StartOIDC(ctx, req.Slug); err != nil {
			return nil, err
		}
	}
	target, err := url.Parse(start.URL)
	if err != nil || (target.Scheme != "https" && target.Scheme != "http") || target.Host == "" {
		return nil, errors.New("backend returned an invalid authorisation URL")
	}
	cookie := &http.Cookie{
		Name: oidcCookie, Value: start.Cookie, Path: s.oidcCookiePath(ctx), Expires: start.Expires.UTC(),
		HttpOnly: true, Secure: s.secureCookies(ctx), SameSite: http.SameSiteLaxMode,
	}
	if start.Cookie == "" || !cookie.Expires.After(time.Now()) || cookie.Valid() != nil {
		return nil, errors.New("backend returned an invalid OIDC state")
	}
	return oidcRedirect{location: start.URL, cookies: []string{cookie.String()}}, nil
}

// signInErrors are the codes the web UI explains after a failed callback.
var signInErrors = map[string]bool{
	"no_role": true, "not_provisioned": true, "disabled": true, "provider_unavailable": true,
	"invalid_credentials": true, "login_throttled": true, "not_found": true,
}

// CompleteOidcSignIn always answers with a redirect to the web UI, since the
// browser arrives here from the provider: a session cookie on success, or
// `#signin-error=<code>` on failure. The state cookie is always cleared.
func (s *server) CompleteOidcSignIn(ctx context.Context, req gen.CompleteOidcSignInRequestObject) (gen.CompleteOidcSignInResponseObject, error) {
	backend, err := s.oidc()
	if err != nil {
		return nil, err
	}
	home := mountPath(ctx) + "/"
	cookies := []string{s.expiredOIDCCookie(ctx)}
	state, _ := ctx.Value(oidcCookieKey{}).(string)
	if native, ok := s.backend.(NativeSignInBackend); ok {
		if redirect, challenge := native.NativeOIDCRedirect(ctx, state); redirect != "" {
			return s.completeNativeOIDC(ctx, backend, native, req, state, redirect, challenge, cookies)
		}
	}
	session, err := backend.CompleteOIDC(ctx, req.Slug, state, req.Params)
	if err == nil {
		var value string
		if value, err = s.sessionCookie(ctx, session); err == nil {
			return oidcRedirect{location: home, cookies: append(cookies, value)}, nil
		}
	}
	var throttled *throttledError
	if errors.As(err, &throttled) {
		return oidcRedirect{location: home + "#signin-error=login_throttled", cookies: cookies}, nil
	}
	var p *Problem
	if !errors.As(err, &p) || p == nil || p.Status >= 500 && p.Code != "provider_unavailable" {
		return nil, err
	}
	code := p.Code
	if !signInErrors[code] {
		code = "invalid_credentials"
	}
	return oidcRedirect{location: home + "#signin-error=" + code, cookies: cookies}, nil
}

// completeNativeOIDC answers a native sign-in's callback with a redirect to
// the app: `code` on success, `error` with a sign-in error code otherwise.
func (s *server) completeNativeOIDC(ctx context.Context, backend OIDCBackend, native NativeSignInBackend,
	req gen.CompleteOidcSignInRequestObject, state, redirect, challenge string, cookies []string) (gen.CompleteOidcSignInResponseObject, error) {
	session, err := backend.CompleteOIDC(ctx, req.Slug, state, req.Params)
	if err == nil {
		var code string
		if code, err = native.NativeExchangeCode(ctx, session.Token, challenge); err == nil {
			return oidcRedirect{location: withQuery(redirect, "code", code), cookies: cookies}, nil
		}
	}
	var throttled *throttledError
	if errors.As(err, &throttled) {
		return oidcRedirect{location: withQuery(redirect, "error", "login_throttled"), cookies: cookies}, nil
	}
	var p *Problem
	if !errors.As(err, &p) || p == nil || p.Status >= 500 && p.Code != "provider_unavailable" {
		return nil, err
	}
	code := p.Code
	if !signInErrors[code] {
		code = "invalid_credentials"
	}
	return oidcRedirect{location: withQuery(redirect, "error", code), cookies: cookies}, nil
}

func (s *server) ListOidcProviders(ctx context.Context, _ gen.ListOidcProvidersRequestObject) (gen.ListOidcProvidersResponseObject, error) {
	backend, err := s.oidc()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListOIDCProviders(ctx)
	return gen.ListOidcProviders200JSONResponse(body), err
}

func (s *server) CreateOidcProvider(ctx context.Context, req gen.CreateOidcProviderRequestObject) (gen.CreateOidcProviderResponseObject, error) {
	backend, err := s.oidc()
	if err != nil {
		return nil, err
	}
	body, err := backend.CreateOIDCProvider(ctx, trimOIDCInput(*req.Body))
	return gen.CreateOidcProvider201JSONResponse(body), err
}

func (s *server) ReplaceOidcProvider(ctx context.Context, req gen.ReplaceOidcProviderRequestObject) (gen.ReplaceOidcProviderResponseObject, error) {
	backend, err := s.oidc()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceOIDCProvider(ctx, req.ProviderId.String(), trimOIDCInput(*req.Body))
	return gen.ReplaceOidcProvider200JSONResponse(body), err
}

func (s *server) DeleteOidcProvider(ctx context.Context, req gen.DeleteOidcProviderRequestObject) (gen.DeleteOidcProviderResponseObject, error) {
	backend, err := s.oidc()
	if err != nil {
		return nil, err
	}
	if err := backend.DeleteOIDCProvider(ctx, req.ProviderId.String()); err != nil {
		return nil, err
	}
	return gen.DeleteOidcProvider204Response{}, nil
}

func trimOIDCInput(input gen.OidcProviderInput) gen.OidcProviderInput {
	input.Slug, input.Issuer, input.ClientId = strings.TrimSpace(input.Slug), strings.TrimSpace(input.Issuer), strings.TrimSpace(input.ClientId)
	return input
}

// isOIDCCallback matches GET /api/v1/auth/oidc/{slug}/callback.
func isOIDCCallback(r *http.Request) bool {
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/auth/oidc/")
	if !ok || r.Method != http.MethodGet {
		return false
	}
	slug, tail, ok := strings.Cut(rest, "/")
	return ok && slug != "" && tail == "callback"
}
