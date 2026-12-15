package httpapi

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
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

const sessionCookie = "bonnyread_session"

func (s *server) guard(next http.Handler, mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := rand.Text()
		ctx := context.WithValue(r.Context(), requestIDKey, id)
		r = r.WithContext(ctx)
		slog.DebugContext(ctx, "HTTP API request", "request_id", id, "method", r.Method)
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
				writeError(w, ctx, &Problem{Status: 403, Code: "csrf_rejected", Detail: "Unsafe requests must come from the configured origin."})
				return
			}
		}
		if fallback, pattern := mux.Handler(r); pattern == "" {
			fallback.ServeHTTP(&routingProblemWriter{ResponseWriter: w, ctx: ctx}, r)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/auth/logout" {
			w = logoutCookieWriter{ResponseWriter: w, value: s.expiredSessionCookie(ctx)}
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
	case "apikey", "api_key", "access_token", "token", "session", "password", sessionCookie:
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
func (s *server) authenticate(r *http.Request) (Principal, string, error) {
	unauthenticated := &Problem{Status: 401, Code: "unauthenticated", Detail: "A valid session or API key is required."}
	if headerCredential(r) {
		authorization, keys := r.Header.Values("Authorization"), r.Header.Values("X-Api-Key")
		if len(authorization)+len(keys) != 1 {
			return Principal{}, "", &Problem{Status: 400, Code: "ambiguous_credentials", Detail: "Send exactly one credential header."}
		}
		secret := ""
		if len(keys) == 1 {
			secret = strings.TrimSpace(keys[0])
		} else if scheme, value, ok := strings.Cut(authorization[0], " "); ok && strings.EqualFold(scheme, "Bearer") {
			secret = strings.TrimSpace(value)
		}
		if !strings.HasPrefix(secret, "brk_") {
			return Principal{}, "", unauthenticated
		}
		return s.resolve(r.Context(), CredentialAPIKey, secret, unauthenticated)
	}
	cookies := r.CookiesNamed(sessionCookie)
	if len(cookies) == 1 && cookies[0].Value != "" {
		return s.resolve(r.Context(), CredentialSession, cookies[0].Value, unauthenticated)
	}
	return Principal{}, "", unauthenticated
}

func (s *server) resolve(ctx context.Context, kind CredentialKind, secret string, unauthenticated error) (Principal, string, error) {
	principal, err := s.backend.Authenticate(ctx, kind, secret)
	if err != nil {
		var p *Problem
		if errors.As(err, &p) && p != nil && p.Status == 401 {
			return Principal{}, "", p
		}
		return Principal{}, "", err
	}
	if !principal.Authenticated() || principal.CredentialKind != kind {
		return Principal{}, "", unauthenticated
	}
	return principal, secret, nil
}

// authorize applies the operation's declared x-permission and identity
// extensions to the principal. It is the only permission check on routes
// (IAM-007, IAM-060, API-031).
func (s *server) authorize(ctx context.Context, operation string, permission string, extensions map[string]any, principal Principal) error {
	if principal.TOTPEnrolmentRequired && extensions["x-allowed-before-totp"] != true {
		return &Problem{Status: 403, Code: "totp_enrolment_required", Detail: "Set up two-step verification before using this server."}
	}
	if extensions["x-session-only"] == true && principal.CredentialKind != CredentialSession {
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

func (s *server) Login(ctx context.Context, req gen.LoginRequestObject) (gen.LoginResponseObject, error) {
	info, _ := ctx.Value(requestInfoKey).(requestInfo)
	if retry := s.logins.admit(time.Now(), info.peer); retry > 0 {
		return loginThrottled{ctx: ctx, retry: retry}, nil
	}
	session, err := s.backend.Login(ctx, req.Body.Username, deref(req.Body.Password))
	if err != nil {
		return nil, invalidCredentials(err)
	}
	if session.Step == LoginStepTOTP {
		if session.Challenge == "" || session.Token != "" {
			return nil, errors.New("backend returned an invalid TOTP challenge")
		}
		return gen.Login200JSONResponse{Body: gen.LoginStep{Step: gen.Totp, Challenge: &session.Challenge}}, nil
	}
	value, err := s.sessionCookie(ctx, session)
	if err != nil {
		return nil, err
	}
	if session.Step == LoginStepEnrolTOTP {
		return gen.Login200JSONResponse{Body: gen.LoginStep{Step: gen.EnrolTotp}, Headers: gen.Login200ResponseHeaders{SetCookie: &value}}, nil
	}
	return gen.Login204Response{Headers: gen.Login204ResponseHeaders{SetCookie: &value}}, nil
}

// LoginTotp completes a sign-in with a TOTP or recovery code. The same
// process-local admission limit as password sign-in applies (IAM-058).
func (s *server) LoginTotp(ctx context.Context, req gen.LoginTotpRequestObject) (gen.LoginTotpResponseObject, error) {
	info, _ := ctx.Value(requestInfoKey).(requestInfo)
	if retry := s.logins.admit(time.Now(), info.peer); retry > 0 {
		return loginTotpThrottled{loginThrottled{ctx: ctx, retry: retry}}, nil
	}
	code, recovery := deref(req.Body.Code), deref(req.Body.RecoveryCode)
	if (code == "") == (recovery == "") {
		return nil, &Problem{Status: 400, Code: "validation_failed", Detail: "Send either a code or a recovery code."}
	}
	session, err := s.backend.LoginTOTP(ctx, deref(req.Body.Challenge), code, recovery)
	if err != nil {
		return nil, invalidCredentials(err)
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

func (s *server) sessionCookie(ctx context.Context, session LoginSession) (string, error) {
	cookie := &http.Cookie{
		Name: sessionCookie, Value: session.Token, Path: mountPath(ctx) + "/", Expires: session.ExpiresAt.UTC(),
		HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode,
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
	if info.token == "" || info.principal.CredentialKind != CredentialSession {
		return nil, &Problem{Status: 401, Code: "unauthenticated", Detail: "A valid session is required."}
	}
	if err := s.backend.Logout(ctx, info.token); err != nil {
		return nil, err
	}
	s.streams.revoke(info.token)
	value := s.expiredSessionCookie(ctx)
	return gen.Logout204Response{Headers: gen.Logout204ResponseHeaders{SetCookie: &value}}, nil
}

func (s *server) expiredSessionCookie(ctx context.Context) string {
	return (&http.Cookie{
		Name: sessionCookie, Path: mountPath(ctx) + "/", MaxAge: -1, Expires: time.Unix(0, 0).UTC(),
		HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode,
	}).String()
}

// The contract middleware can reject an expired session before Logout runs.
type logoutCookieWriter struct {
	http.ResponseWriter
	value string
}

func (w logoutCookieWriter) WriteHeader(status int) {
	if status == http.StatusUnauthorized {
		w.Header().Add("Set-Cookie", w.value)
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

const loginWindow = 15 * time.Minute

type loginLimiter struct {
	mu     sync.Mutex
	until  time.Time
	total  int
	byPeer map[string]int
}

func (l *loginLimiter) admit(now time.Time, peer string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !now.Before(l.until) {
		l.until = now.Add(loginWindow)
		l.total = 0
		l.byPeer = make(map[string]int)
	}
	if l.total >= 120 || l.byPeer[peer] >= 30 {
		return l.until.Sub(now)
	}
	l.total++
	l.byPeer[peer]++
	return 0
}

type loginThrottled struct {
	ctx   context.Context
	retry time.Duration
}

type loginTotpThrottled struct{ loginThrottled }

func (l loginTotpThrottled) VisitLoginTotpResponse(w http.ResponseWriter) error {
	return l.VisitLoginResponse(w)
}

func (l loginThrottled) VisitLoginResponse(w http.ResponseWriter) error {
	w.Header().Set("Retry-After", strconv.FormatInt(int64((l.retry+time.Second-1)/time.Second), 10))
	writeError(w, l.ctx, &Problem{Status: 429, Code: "login_throttled", Detail: "Too many sign-in attempts. Try again later."})
	return nil
}
