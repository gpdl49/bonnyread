package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/platform/localpeer"
	"github.com/gpdl49/bonnyread/internal/platform/logging"
)

type LocalDevice struct {
	Name string `json:"name"`
}

type LocalTOTP struct {
	Secret string `json:"secret"`
	Code   string `json:"code"`
}

type LocalPairComplete struct {
	PairingID string      `json:"pairingId"`
	Username  string      `json:"username"`
	Password  string      `json:"password"`
	TOTP      *LocalTOTP  `json:"totp,omitempty"`
	Device    LocalDevice `json:"device"`
}

type LocalPairResult struct {
	Step             string   `json:"step,omitempty"`
	PairingID        string   `json:"pairingId,omitempty"`
	DeviceCredential string   `json:"deviceCredential,omitempty"`
	RecoveryCodes    []string `json:"recoveryCodes,omitempty"`
}

// LocalOwnerResetPath is served only on the OS-authenticated local endpoint.
const LocalOwnerResetPath = "/api/v1/local/reset-password"

type LocalOwnerResetInput struct {
	Username string `json:"username"`
	Password []byte `json:"password"` // Base64 preserves the password file’s exact bytes.
}

type LocalPairingBackend interface {
	LocalMeta(context.Context) (any, error)
	BeginLocalPair(context.Context, identity.LocalDevice) (identity.LocalPairResult, error)
	CompleteLocalPair(context.Context, identity.LocalPairComplete) (identity.LocalPairResult, error)
	AuditLocalPeerDenied(context.Context) error
	AuditOwnerResetPeerDenied(context.Context) error
	ResetOwnerPassword(context.Context, string, string) (identity.OwnerPasswordResetResult, error)
	// SetupURL returns a fresh first-Owner setup URL (`bonnyread setup-url`,
	// API-094, API-100). Only break-glass peers reach it.
	SetupURL(context.Context) (string, error)
}

// LocalSetupURL is the body of POST /api/v1/local/setup-url.
type LocalSetupURL struct {
	URL string `json:"url"`
}

// NewLocalPairingHandler is passed only to the local IPC server. Its peer
// gate also denies requests absent a kernel principal, even if mis-mounted.
func NewLocalPairingHandler(backend LocalPairingBackend) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := rand.Text()
		// A pairing step runs to completion once read. net/http cancels the
		// request context when its background read of the connection fails,
		// which happens on the Windows named pipe while the client is still
		// waiting for the answer. The backend bounds each call itself.
		ctx := logging.WithRequestID(context.WithoutCancel(r.Context()), id)
		w.Header().Set("X-Request-Id", id)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		operation := r.URL.EscapedPath()
		switch operation {
		case "/api/v1/meta", "/api/v1/local/pair", "/api/v1/local/pair/complete", "/api/v1/local/setup-url", LocalOwnerResetPath:
			ctx = context.WithValue(ctx, requestInfoKey, requestInfo{operation: operation})
		}

		peer := localpeer.FromContext(ctx)
		if operation == LocalOwnerResetPath && (!peer.Allowed || peer.Subject == "" || !peer.BreakGlass) {
			if err := backend.AuditOwnerResetPeerDenied(ctx); err != nil {
				slog.WarnContext(ctx, "Could not record Owner reset denial", "error", err)
			}
			writeProblem(w, ctx, Problem{Status: 403, Code: "local_peer_not_allowed", Detail: "Only the service account or an administrator may reset the Owner password."}, nil)
			return
		}
		if !peer.Allowed || peer.Subject == "" {
			if err := backend.AuditLocalPeerDenied(ctx); err != nil {
				slog.WarnContext(ctx, "Could not record local endpoint denial", "error", err)
			}
			writeProblem(w, ctx, Problem{Status: 403, Code: "local_peer_not_allowed", Detail: "The OS account may not use the local endpoint."}, nil)
			return
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		for name, values := range query {
			if queryCredential(name, values) || name == "pairingId" {
				writeError(w, ctx, &Problem{Status: 400, Code: "query_credential_rejected", Detail: "Credentials may not be sent in the query string."})
				return
			}
		}
		if err != nil || len(query) != 0 || r.URL.IsAbs() || r.ProtoMajor != 1 || r.ProtoMinor != 1 {
			writeValidation(w, ctx, "/", "Use HTTP/1.1 with an origin-form target and no query string.")
			return
		}
		if r.Method == http.MethodPost && (len(r.Header.Values("Origin")) > 0 || len(r.Header.Values("Sec-Fetch-Site")) > 0) {
			writeError(w, ctx, &Problem{Status: 403, Code: "csrf_rejected", Detail: "Local pairing requires a native client."})
			return
		}

		var body any
		switch {
		case r.Method == http.MethodGet && operation == "/api/v1/meta":
			body, err = backend.LocalMeta(ctx)
		case r.Method == http.MethodPost && operation == "/api/v1/local/pair":
			var input struct {
				Device LocalDevice `json:"device"`
			}
			if !readLocalJSON(w, r, ctx, &input) {
				return
			}
			result, pairErr := backend.BeginLocalPair(ctx, identity.LocalDevice(input.Device))
			body, err = LocalPairResult(result), pairErr
		case r.Method == http.MethodPost && operation == "/api/v1/local/pair/complete":
			var input LocalPairComplete
			if !readLocalJSON(w, r, ctx, &input) {
				return
			}
			var proof *identity.LocalTOTP
			if input.TOTP != nil {
				proof = new(identity.LocalTOTP(*input.TOTP))
			}
			result, pairErr := backend.CompleteLocalPair(ctx, identity.LocalPairComplete{
				PairingID: input.PairingID, Username: input.Username, Password: input.Password,
				TOTP: proof, Device: identity.LocalDevice(input.Device),
			})
			body, err = LocalPairResult(result), pairErr
		case r.Method == http.MethodPost && operation == LocalOwnerResetPath:
			var input LocalOwnerResetInput
			if !readLocalJSON(w, r, ctx, &input) {
				return
			}
			body, err = backend.ResetOwnerPassword(ctx, input.Username, string(input.Password))
			clear(input.Password)
		case r.Method == http.MethodPost && operation == "/api/v1/local/setup-url":
			if !peer.BreakGlass {
				if err := backend.AuditLocalPeerDenied(ctx); err != nil {
					slog.WarnContext(ctx, "Could not record local endpoint denial", "error", err)
				}
				writeProblem(w, ctx, Problem{Status: 403, Code: "local_peer_not_allowed", Detail: "Only the service account or an administrator may print the setup URL."}, nil)
				return
			}
			if r.ContentLength != 0 {
				writeValidation(w, ctx, "/", "This operation does not accept a request body.")
				return
			}
			var setupURL string
			if setupURL, err = backend.SetupURL(ctx); err == nil {
				body = LocalSetupURL{URL: setupURL}
			}
		default:
			writeError(w, ctx, &Problem{Status: 404, Code: "not_found", Detail: "No such local endpoint."})
			return
		}
		if err != nil {
			writeError(w, ctx, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	})
}

func readLocalJSON(w http.ResponseWriter, r *http.Request, ctx context.Context, out any) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		writeValidation(w, ctx, "/", "Send an application/json body.")
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil || !errors.Is(decoder.Decode(new(any)), io.EOF) {
		writeValidation(w, ctx, "/", "Send one valid JSON object.")
		return false
	}
	return true
}
