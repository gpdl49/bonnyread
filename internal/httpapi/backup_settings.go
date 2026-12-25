package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

type backupSettingsBackend interface {
	GetBackupSettings(context.Context) (gen.BackupSettings, error)
	ReplaceBackupSettings(context.Context, gen.BackupSettingsInput) (gen.BackupSettings, error)
}

func (s *server) backupSettingsBackend() (backupSettingsBackend, error) {
	backend, ok := s.backend.(backupSettingsBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage backup settings."}
	}
	return backend, nil
}

func (s *server) GetBackupSettings(ctx context.Context, _ gen.GetBackupSettingsRequestObject) (gen.GetBackupSettingsResponseObject, error) {
	backend, err := s.backupSettingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetBackupSettings(ctx)
	return gen.GetBackupSettings200JSONResponse(body), err
}

func (s *server) ReplaceBackupSettings(ctx context.Context, req gen.ReplaceBackupSettingsRequestObject) (gen.ReplaceBackupSettingsResponseObject, error) {
	backend, err := s.backupSettingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceBackupSettings(ctx, *req.Body)
	return gen.ReplaceBackupSettings200JSONResponse(body), err
}
