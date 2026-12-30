package api

import (
	"context"
	"crypto/rand"
	"github.com/gpdl49/bonnyread/internal/platform/logging"
	"net/http"
)

// RequirePermission serves next only to a credential that grants permission,
// authenticated and authorised as on contract routes (header credential or
// session cookie; denials are audited, IAM-091). It guards admin-listener
// endpoints outside the contract, such as /debug/pprof (DEP-011).
func RequirePermission(backend Backend, operation, permission string, next http.Handler) http.Handler {
	s := &server{backend: backend}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := logging.WithRequestID(r.Context(), rand.Text())
		ctx = context.WithValue(ctx, requestInfoKey, requestInfo{operation: operation, peer: peerIP(r.RemoteAddr), userAgent: r.UserAgent()})
		r = r.WithContext(ctx)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		principal, _, err := s.authenticate(r)
		if err != nil {
			writeError(w, ctx, err)
			return
		}
		ctx = WithPrincipal(ctx, principal)
		if err := s.authorize(ctx, operation, permission, nil, principal); err != nil {
			writeError(w, ctx, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
