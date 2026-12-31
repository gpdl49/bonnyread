package api

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/logging"
)

const (
	sessionCookie       = "__Host-br_session"
	plainSessionCookie  = "br_session"
	legacySessionCookie = "bonnyread_session"
)

// The configured browser-facing origin covers TLS terminated by an ingress.
// Direct TLS also counts because the LAN listener serves HTTP and HTTPS on
// the same port. Forwarded headers and the request Host cannot change this.
func (s *server) sessionCookieName(tls bool) string {
	if s.secure || s.loopback || tls {
		return sessionCookie
	}
	return plainSessionCookie
}

func (s *server) guard(next http.Handler, mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := rand.Text()
		ctx := logging.WithRequestID(r.Context(), id)
		r = r.WithContext(ctx)
		w.Header().Set("X-Request-Id", id)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		query, err := url.ParseQuery(r.URL.RawQuery)
		for name, values := range query {
			if queryCredential(name, values) {
				writeError(w, ctx, &Problem{Status: 400, Code: "query_credential_rejected", Detail: "Credentials may not be sent in the query string."})
				return
			}
		}
		if err != nil {
			writeValidation(w, ctx, "/query", "The query string is malformed.")
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		default:
			// Header credentials cannot be sent cross-origin without CORS, and
			// they make the request ignore cookies (IAM-009).
			if !headerCredential(r) && !s.sameOrigin(r) {
				if !nativeCaller(r) {
					writeError(w, ctx, &Problem{Status: 403, Code: "csrf_rejected", Detail: "Unsafe requests must come from the configured origin."})
					return
				}
				ctx = context.WithValue(ctx, nativeCallerKey{}, true)
				r = r.WithContext(ctx)
			}
		}
		if fallback, pattern := mux.Handler(r); pattern == "" {
			fallback.ServeHTTP(&routingProblemWriter{ResponseWriter: w, ctx: ctx}, r)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/setup/complete" {
			if cookies := r.CookiesNamed(setupCookie); len(cookies) == 1 {
				r = r.WithContext(context.WithValue(ctx, setupTokenKey{}, cookies[0].Value))
			}
			w = setupCookieWriter{ResponseWriter: w, value: s.expiredSetupCookie(ctx)}
		}
		if isOIDCCallback(r) {
			if cookies := r.CookiesNamed(oidcCookie); len(cookies) == 1 {
				r = r.WithContext(context.WithValue(ctx, oidcCookieKey{}, cookies[0].Value))
			}
		}
		next.ServeHTTP(w, r)
	})
}

type routingProblemWriter struct {
	http.ResponseWriter
	ctx          context.Context
	suppressBody bool
}

func (w *routingProblemWriter) WriteHeader(status int) {
	if status < 400 {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.suppressBody = true
	code := "validation_failed"
	if status == 404 {
		code = "not_found"
	}
	writeError(w.ResponseWriter, w.ctx, &Problem{Status: status, Code: code, Detail: http.StatusText(status)})
}

func (w *routingProblemWriter) Write(p []byte) (int, error) {
	if w.suppressBody {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

func queryCredential(name string, values []string) bool {
	switch strings.ToLower(name) {
	case "apikey", "api_key", "access_token", "token", "session", "password", "plextoken", "x-plex-token", "__host-br_session", plainSessionCookie, legacySessionCookie, setupCookie, oidcCookie:
		return true
	}
	if credentialPrefix(name) {
		return true
	}
	for _, value := range values {
		if credentialPrefix(value) {
			return true
		}
	}
	return false
}

func credentialPrefix(value string) bool {
	value = strings.TrimSpace(value)
	return strings.HasPrefix(value, "brd_") || strings.HasPrefix(value, "brk_")
}

func canonicalOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		strings.Contains(raw, "#") || (u.EscapedPath() != "" && u.EscapedPath() != "/") ||
		(u.Scheme != "http" && u.Scheme != "https") || strings.HasSuffix(u.Host, ":") {
		return "", errors.New("expected an HTTP(S) origin")
	}
	port := u.Port()
	if port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || number == 0 {
			return "", errors.New("invalid origin port")
		}
		port = strconv.FormatUint(number, 10)
	}
	if (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
		port = ""
	}
	host := strings.ToLower(u.Hostname())
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return u.Scheme + "://" + host, nil
}

func (s *server) sameOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	fetch := r.Header.Values("Sec-Fetch-Site")
	if len(origins) > 1 || len(fetch) > 1 {
		return false
	}
	if len(fetch) == 1 && fetch[0] != "same-origin" {
		return false
	}
	if len(origins) == 0 {
		return len(fetch) == 1
	}
	origin, err := canonicalOrigin(origins[0])
	return err == nil && origin == s.origin
}

func headerCredential(r *http.Request) bool {
	return len(r.Header.Values("Authorization")) > 0 || len(r.Header.Values("X-Api-Key")) > 0
}

// authenticate resolves the request credential. A request with an
// Authorization or X-Api-Key header is authenticated by that header alone and
// its cookies are ignored; otherwise the session cookie is used (F4 step 1).
func (s *server) authenticateCredential(r *http.Request) (access.Principal, string, error) {
	unauthenticated := &Problem{Status: 401, Code: "unauthenticated", Detail: "A valid session or API key is required."}
	if headerCredential(r) {
		authorization, keys := r.Header.Values("Authorization"), r.Header.Values("X-Api-Key")
		if len(authorization)+len(keys) != 1 {
			return access.Principal{}, "", &Problem{Status: 400, Code: "ambiguous_credentials", Detail: "Send exactly one credential header."}
		}
		secret := ""
		if len(keys) == 1 {
			secret = strings.TrimSpace(keys[0])
		} else if scheme, value, ok := strings.Cut(authorization[0], " "); ok && strings.EqualFold(scheme, "Bearer") {
			secret = strings.TrimSpace(value)
		}
		if len(authorization) == 1 && strings.HasPrefix(secret, "brd_") {
			return s.resolve(r.Context(), access.CredentialDevice, secret, unauthenticated)
		}
		if !strings.HasPrefix(secret, "brk_") {
			return access.Principal{}, "", unauthenticated
		}
		return s.resolve(r.Context(), access.CredentialAPIKey, secret, unauthenticated)
	}
	cookies := r.CookiesNamed(s.sessionCookieName(r.TLS != nil))
	if len(cookies) == 1 && cookies[0].Value != "" {
		return s.resolve(r.Context(), access.CredentialSession, cookies[0].Value, unauthenticated)
	}
	return access.Principal{}, "", unauthenticated
}

func (s *server) resolve(ctx context.Context, kind access.CredentialKind, secret string, unauthenticated error) (access.Principal, string, error) {
	principal, err := s.backend.Authenticate(ctx, kind, secret)
	if err != nil {
		var p *Problem
		if errors.As(err, &p) && p != nil && p.Status == 401 {
			return access.Principal{}, "", p
		}
		return access.Principal{}, "", err
	}
	if !principal.Authenticated() || principal.CredentialKind != kind {
		return access.Principal{}, "", unauthenticated
	}
	return principal, secret, nil
}

func checkTOTPEnrolment(p access.Principal, allowedBeforeEnrolment bool) error {
	if p.TOTPEnrolmentRequired && !allowedBeforeEnrolment {
		return &Problem{Status: 403, Code: "totp_enrolment_required", Detail: "Set up two-step verification before using this server."}
	}
	return nil
}

// authorize applies the operation's declared x-permission and identity
// extensions to the principal. It is the only permission check on routes
// (IAM-007, IAM-060, API-031).
func (s *server) authorize(ctx context.Context, operation string, permission string, extensions map[string]any, principal access.Principal) error {
	if err := checkTOTPEnrolment(principal, extensions["x-allowed-before-totp"] == true); err != nil {
		return err
	}
	if extensions["x-session-only"] == true && principal.CredentialKind != access.CredentialSession {
		return s.deny(ctx, operation, permission, "This operation requires a browser session.")
	}
	if permission == "authenticated" || principal.Can(permission) {
		return nil
	}
	return s.deny(ctx, operation, permission, "The credential does not grant this operation.")
}

// deny records a denied request (IAM-091) and returns 403 forbidden.
func (s *server) deny(ctx context.Context, operation, permission, detail string) error {
	if auditor, ok := s.backend.(IdentityBackend); ok {
		if err := auditor.AuditDenied(ctx, operation, permission); err != nil {
			slog.WarnContext(ctx, "Could not record denied request", "error", err)
		}
	}
	return &Problem{Status: 403, Code: "forbidden", Detail: detail}
}

// Login delegates throttling to the backend, which keeps the IAM-058
// counters in the database and returns a Throttled error while refusing.
func (s *server) Login(ctx context.Context, req gen.LoginRequestObject) (gen.LoginResponseObject, error) {
	device, native, err := nativeDevice(ctx, req.Body.Client, req.Body.Device)
	if err != nil {
		return nil, err
	}
	var backend NativeSignInBackend
	if native {
		if backend, err = s.native(); err != nil {
			return nil, err
		}
	}
	session, err := s.backend.Login(ctx, req.Body.Username, deref(req.Body.Password))
	if err != nil {
		return nil, invalidCredentials(err)
	}
	if session.Step == identity.LoginStepTOTP {
		if session.Challenge == "" || session.Token != "" {
			return nil, errors.New("backend returned an invalid TOTP challenge")
		}
		return gen.Login200JSONResponse{Body: gen.LoginStep{Step: gen.LoginStepStepTotp, Challenge: &session.Challenge}}, nil
	}
	if native {
		// API-102: a device credential instead of a cookie. A session
		// limited to TOTP enrolment is not converted.
		if session.Step == identity.LoginStepEnrolTOTP {
			_ = s.backend.Logout(ctx, session.Token)
			return nil, &Problem{Status: 403, Code: "totp_enrolment_required", Detail: "Set up two-factor authentication in the browser, then sign in again."}
		}
		credential, err := backend.NativeDevice(ctx, session.Token, device, "password")
		if err != nil {
			return nil, err
		}
		return gen.Login200JSONResponse{Body: gen.LoginStep{Step: gen.LoginStepStepDevice, DeviceCredential: &credential}}, nil
	}
	value, err := s.sessionCookie(ctx, session)
	if err != nil {
		return nil, err
	}
	if session.Step == identity.LoginStepEnrolTOTP {
		return gen.Login200JSONResponse{Body: gen.LoginStep{Step: gen.LoginStepStepEnrolTotp}, Headers: gen.Login200ResponseHeaders{SetCookie: &value}}, nil
	}
	return gen.Login204Response{Headers: gen.Login204ResponseHeaders{SetCookie: &value}}, nil
}

// LoginTotp completes a sign-in with a TOTP or recovery code. The backend
// applies the same login throttling as password sign-in (IAM-058).
func (s *server) LoginTotp(ctx context.Context, req gen.LoginTotpRequestObject) (gen.LoginTotpResponseObject, error) {
	code, recovery := deref(req.Body.Code), deref(req.Body.RecoveryCode)
	if (code == "") == (recovery == "") {
		return nil, &Problem{Status: 400, Code: "validation_failed", Detail: "Send either a code or a recovery code."}
	}
	device, native, err := nativeDevice(ctx, req.Body.Client, req.Body.Device)
	if err != nil {
		return nil, err
	}
	var backend NativeSignInBackend
	if native {
		if backend, err = s.native(); err != nil {
			return nil, err
		}
	}
	session, err := s.backend.LoginTOTP(ctx, deref(req.Body.Challenge), code, recovery)
	if err != nil {
		return nil, invalidCredentials(err)
	}
	if native {
		credential, err := backend.NativeDevice(ctx, session.Token, device, "password")
		if err != nil {
			return nil, err
		}
		return gen.LoginTotp200JSONResponse{DeviceCredential: credential}, nil
	}
	value, err := s.sessionCookie(ctx, session)
	if err != nil {
		return nil, err
	}
	return gen.LoginTotp204Response{Headers: gen.LoginTotp204ResponseHeaders{SetCookie: &value}}, nil
}

func invalidCredentials(err error) error {
	var p *Problem
	if errors.As(err, &p) && p != nil && p.Status == 401 {
		return &Problem{Status: 401, Code: "invalid_credentials", Detail: "The username or password is invalid."}
	}
	return err
}

func (s *server) sessionCookie(ctx context.Context, session identity.LoginSession) (string, error) {
	info, _ := ctx.Value(requestInfoKey).(requestInfo)
	name := s.sessionCookieName(info.tls)
	cookie := &http.Cookie{
		Name: name, Value: session.Token, Path: "/", Expires: session.ExpiresAt.UTC(),
		HttpOnly: true, Secure: name == sessionCookie, SameSite: http.SameSiteLaxMode,
	}
	if cookie.Value == "" || !cookie.Expires.After(time.Now()) || cookie.Valid() != nil {
		return "", errors.New("backend returned an invalid login session")
	}
	return cookie.String(), nil
}

// Logout revokes the session that authenticated the request, closes its event
// streams on this process and expires the cookie with the attributes Login set.
func (s *server) Logout(ctx context.Context, _ gen.LogoutRequestObject) (gen.LogoutResponseObject, error) {
	info, _ := ctx.Value(requestInfoKey).(requestInfo)
	if info.token == "" || info.principal.CredentialKind != access.CredentialSession {
		return nil, &Problem{Status: 401, Code: "unauthenticated", Detail: "A valid session is required."}
	}
	// Read the provider logout URL first: Logout deletes the session row.
	endSession := ""
	if backend, ok := s.backend.(OIDCBackend); ok {
		endSession = backend.EndSessionURL(ctx, info.token)
	}
	if err := s.backend.Logout(ctx, info.token); err != nil {
		return nil, err
	}
	s.streams.revoke(info.token)
	name := s.sessionCookieName(info.tls)
	value := expiredSessionCookie(name, "/", name == sessionCookie)
	if endSession != "" {
		return gen.Logout200JSONResponse{Body: gen.LogoutResult{EndSessionUrl: endSession},
			Headers: gen.Logout200ResponseHeaders{SetCookie: &value}}, nil
	}
	return gen.Logout204Response{Headers: gen.Logout204ResponseHeaders{SetCookie: &value}}, nil
}

func expiredSessionCookie(name, path string, secure bool) string {
	return (&http.Cookie{
		Name: name, Path: path, MaxAge: -1, Expires: time.Unix(0, 0).UTC(),
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode,
	}).String()
}

func (s *server) sessionCookieResponse(w http.ResponseWriter, r *http.Request, operation string) http.ResponseWriter {
	switch operation {
	case "logout", "login", "loginTotp", "completeSetup", "completeOidcSignIn", "signInWithMediaServer":
	default:
		return w
	}
	name := s.sessionCookieName(r.TLS != nil)
	writer := sessionCookieWriter{
		ResponseWriter: w,
		session:        name + "=",
		legacy:         expiredSessionCookie(legacySessionCookie, mountPath(r.Context())+"/", s.secure || r.TLS != nil),
	}
	if operation == "logout" {
		// The contract middleware can reject an expired session before Logout runs.
		writer.expired = expiredSessionCookie(name, "/", name == sessionCookie)
	}
	return writer
}

type sessionCookieWriter struct {
	http.ResponseWriter
	session string
	legacy  string
	expired string
}

func (w sessionCookieWriter) WriteHeader(status int) {
	if status == http.StatusUnauthorized && w.expired != "" {
		w.Header().Add("Set-Cookie", w.expired)
	}
	// The generated visitors set a single cookie header. Append the legacy
	// deletion after they have set the new cookie and before sending headers.
	for _, value := range w.Header().Values("Set-Cookie") {
		if strings.HasPrefix(value, w.session) {
			w.Header().Add("Set-Cookie", w.legacy)
			break
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func peerIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.WithZone("").Unmap().String()
	}
	return "unknown"
}

type loginThrottled struct {
	ctx   context.Context
	retry time.Duration
}

func (l loginThrottled) VisitLoginResponse(w http.ResponseWriter) error {
	w.Header().Set("Retry-After", strconv.FormatInt(int64((l.retry+time.Second-1)/time.Second), 10))
	writeError(w, l.ctx, &Problem{Status: 429, Code: "login_throttled", Detail: "Too many sign-in attempts. Try again later."})
	return nil
}
