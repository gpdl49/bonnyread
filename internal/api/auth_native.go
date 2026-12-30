package api

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

// NativeSignInBackend issues device credentials to native apps that sign in
// with a password or through OIDC in the system browser (API-102, RFC 8252).
type NativeSignInBackend interface {
	// NativeDevice replaces a session that a sign-in just created with a
	// device credential named device, and returns its bearer.
	NativeDevice(ctx context.Context, sessionToken, device, method string) (string, error)
	// StartNativeOIDC is StartOIDC for a native app: the redirect URI and
	// the app's S256 code challenge travel in the signed state cookie.
	StartNativeOIDC(ctx context.Context, slug, redirect, codeChallenge string) (identity.OIDCStart, error)
	// NativeOIDCRedirect returns the native redirect URI recorded in a
	// valid state cookie, or "" for a web sign-in.
	NativeOIDCRedirect(ctx context.Context, cookie string) (redirect, codeChallenge string)
	// NativeExchangeCode wraps the session of a completed native OIDC
	// sign-in in a single-use code valid 60 seconds.
	NativeExchangeCode(ctx context.Context, sessionToken, codeChallenge string) (string, error)
	// NativeExchange checks the code and verifier and returns a device
	// credential. Failures are 401 invalid_credentials and are throttled.
	NativeExchange(ctx context.Context, code, verifier, device string) (string, error)
}

func (s *server) native() (NativeSignInBackend, error) {
	backend, ok := s.backend.(NativeSignInBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not support native sign-in."}
	}
	return backend, nil
}

var codeChallengePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// nativeRedirect accepts `bonnyread://auth` or an http loopback URI with an
// explicit port (RFC 8252 §7.1, §7.3).
func nativeRedirect(value string) (string, bool) {
	if value == "bonnyread://auth" {
		return value, true
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Port() == "" {
		return "", false
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !ip.IsLoopback() {
		return "", false
	}
	return u.String(), true
}

// nativeCallerKey marks a request that passed the same-origin check only
// as a native caller (see nativeCaller).
type nativeCallerKey struct{}

// nativeCaller admits a non-browser client to the operations that answer
// with a credential in the body and set no cookie: native sign-in and
// pairing claims (API-099, API-102). Browsers send Origin or Sec-Fetch-Site
// on unsafe requests and cannot suppress them, and a cross-site page cannot
// read the response, so these requests carry no CSRF risk. Login and its
// TOTP step accept such a request only with `client: native`, because the
// web variants set a session cookie (IAM-009).
func nativeCaller(r *http.Request) bool {
	if r.Method != http.MethodPost || len(r.Header.Values("Origin")) > 0 ||
		len(r.Header.Values("Sec-Fetch-Site")) > 0 || len(r.Header.Values("Cookie")) > 0 {
		return false
	}
	switch r.URL.Path {
	case "/api/v1/auth/login", "/api/v1/auth/login/totp", "/api/v1/auth/native/exchange", "/api/v1/pairing/claim":
		return true
	}
	return false
}

func nativeDevice(ctx context.Context, client *gen.SignInClient, device *gen.PairingDevice) (string, bool, error) {
	if client == nil || *client != gen.SignInClientNative {
		if ctx.Value(nativeCallerKey{}) != nil {
			return "", false, &Problem{Status: 403, Code: "csrf_rejected", Detail: "Unsafe requests must come from the configured origin."}
		}
		if device != nil {
			return "", false, &Problem{Status: 422, Code: "validation_failed", Detail: "A device is sent only with client native."}
		}
		return "", false, nil
	}
	if device == nil || strings.TrimSpace(device.Name) == "" || strings.ContainsFunc(device.Name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", false, &Problem{Status: 422, Code: "validation_failed", Detail: "A native sign-in needs a device name."}
	}
	return device.Name, true, nil
}

// withQuery appends key=value to a redirect URI that has no query.
func withQuery(redirect, key, value string) string {
	return redirect + "?" + url.Values{key: {value}}.Encode()
}

func (s *server) ExchangeNativeCode(ctx context.Context, req gen.ExchangeNativeCodeRequestObject) (gen.ExchangeNativeCodeResponseObject, error) {
	backend, err := s.native()
	if err != nil {
		return nil, err
	}
	name, _, err := nativeDevice(ctx, new(gen.SignInClientNative), &req.Body.Device)
	if err != nil {
		return nil, err
	}
	credential, err := backend.NativeExchange(ctx, deref(req.Body.Code), deref(req.Body.CodeVerifier), name)
	if err != nil {
		return nil, invalidCredentials(err)
	}
	return gen.ExchangeNativeCode200JSONResponse{DeviceCredential: credential}, nil
}
