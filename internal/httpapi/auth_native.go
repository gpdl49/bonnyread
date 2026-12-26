package httpapi

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// NativeSignInBackend issues device credentials to native apps that sign in
// with a password or through OIDC in the system browser (API-102, RFC 8252).
type NativeSignInBackend interface {
	// NativeDevice replaces a session that a sign-in just created with a
	// device credential named device, and returns its bearer.
	NativeDevice(ctx context.Context, sessionToken, device, method string) (string, error)
	// StartNativeOIDC is StartOIDC for a native app: the redirect URI and
	// the app's S256 code challenge travel in the signed state cookie.
	StartNativeOIDC(ctx context.Context, slug, redirect, codeChallenge string) (OIDCStart, error)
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

func nativeDevice(client *gen.SignInClient, device *gen.PairingDevice) (string, bool, error) {
	if client == nil || *client != gen.SignInClientNative {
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
	name, _, err := nativeDevice(new(gen.SignInClientNative), &req.Body.Device)
	if err != nil {
		return nil, err
	}
	credential, err := backend.NativeExchange(ctx, deref(req.Body.Code), deref(req.Body.CodeVerifier), name)
	if err != nil {
		return nil, invalidCredentials(err)
	}
	return gen.ExchangeNativeCode200JSONResponse{DeviceCredential: credential}, nil
}
