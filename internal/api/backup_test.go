package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
)

type backupAuthBackend struct{ fakeBackend }

func (b *backupAuthBackend) Authenticate(ctx context.Context, kind access.CredentialKind, token string) (access.Principal, error) {
	if kind == access.CredentialSession && token == "viewer" {
		return access.Principal{UserID: "viewer", Grants: []string{"system:read:health"}, CredentialKind: access.CredentialSession}, nil
	}
	return b.fakeBackend.Authenticate(ctx, kind, token)
}

type unreadUpload struct{ t *testing.T }

func (body unreadUpload) Read([]byte) (int, error) {
	body.t.Fatal("upload body read before validation")
	return 0, nil
}

func (unreadUpload) Close() error { return nil }

func TestImportAuthorisationPrecedesReadingUpload(t *testing.T) {
	handler := handlerFor(t, &backupAuthBackend{})
	for _, tc := range []struct {
		name, cookie, origin, contentType, code string
		status                                  int
	}{
		{"unauthenticated", "", "", "application/octet-stream", "unauthenticated", 401},
		{"forbidden", "viewer", "", "application/octet-stream", "forbidden", 403},
		{"cross origin", "session-token", "https://other.example", "application/octet-stream", "csrf_rejected", 403},
		{"wrong content type", "session-token", "", "application/json", "validation_failed", 415},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := request(http.MethodPost, "/api/v1/backups/import", "placeholder")
			r.Header.Del("Cookie")
			if tc.cookie != "" {
				r.AddCookie(&http.Cookie{Name: sessionCookie, Value: tc.cookie})
			}
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			r.Header.Set("Content-Type", tc.contentType)
			r.Body = unreadUpload{t}
			r.ContentLength = 40 << 20
			checkProblem(t, serve(handler, r), tc.status, tc.code)
		})
	}
}

func TestBackupExportJSONKeepsSharedBodyLimit(t *testing.T) {
	handler := handlerFor(t, &backupAuthBackend{})
	body := `{"sanitised":false}` + strings.Repeat(" ", maxBody)
	response := serve(handler, request(http.MethodPost, "/api/v1/backups/export", body))
	checkProblem(t, response, 413, "validation_failed")
}
