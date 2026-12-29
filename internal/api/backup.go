package api

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/backup"
)

type BackupJobStatus struct {
	ID     string
	State  string
	Detail string
	Code   string // problem code of a failed or cancelled job, when known
}

type BackupBackend interface {
	ListBackups(context.Context) ([]backup.Entry, error)
	OpenBackup(context.Context, string) (*os.File, error)
	DeleteBackup(context.Context, string) error
	StageBackup(context.Context, string, string) error
	QueueBackup(context.Context, bool, bool) (int64, error)
	QueueBackupImport(context.Context, io.Reader, int64, bool) (int64, error)
	BackupJob(context.Context, int64) (BackupJobStatus, error)
}

type streamLengthKey struct{}

func streamRequestType(operation *openapi3.Operation) string {
	enabled, _ := operation.Extensions["x-stream-request-body"].(bool)
	if raw, ok := operation.Extensions["x-stream-request-body"].(json.RawMessage); ok {
		_ = json.Unmarshal(raw, &enabled)
	}
	if enabled && operation.RequestBody != nil && operation.RequestBody.Value.Content.Get("application/octet-stream") != nil {
		return "application/octet-stream"
	}
	return ""
}

// Kin clones request bodies before testing security schemes. Keep the live
// stream out of that copy while running the same contract and security checks.
func prepareStreamValidation(input *openapi3filter.RequestValidationInput, r *http.Request) {
	input.Options.ExcludeRequestBody = true
	input.Request = r.Clone(r.Context())
	input.Request.Body = http.NoBody
	input.Request.GetBody = nil
}

func validateStreamRequest(w http.ResponseWriter, r *http.Request, expected string) bool {
	actual, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || actual != expected {
		writeError(w, r.Context(), &Problem{Status: 415, Code: "validation_failed", Detail: "Send an archive as " + expected + "."})
		return false
	}
	if r.Body == nil || r.Body == http.NoBody {
		writeValidation(w, r.Context(), "", "An archive body is required.")
		return false
	}
	// Large uploads have their own bounded read window after authorization.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(30 * time.Minute))
	return true
}

func (s *server) backupBackend() (BackupBackend, error) {
	backend, ok := s.backend.(BackupBackend)
	if !ok {
		return nil, &Problem{Status: 501, Code: "not_implemented", Detail: "This backend does not manage backups."}
	}
	return backend, nil
}

func (s *server) ListBackups(ctx context.Context, _ gen.ListBackupsRequestObject) (gen.ListBackupsResponseObject, error) {
	backend, err := s.backupBackend()
	if err != nil {
		return nil, err
	}
	entries, err := backend.ListBackups(ctx)
	archives := make([]gen.BackupArchive, 0, len(entries))
	for _, entry := range entries {
		archives = append(archives, gen.BackupArchive{
			Name: entry.Name, Kind: gen.BackupArchiveKind(entry.Kind), Bytes: entry.Size, CreatedAt: entry.CreatedAt,
			Encrypted: entry.Encrypted, Sanitised: entry.Sanitised, LegacyRaw: entry.LegacyRaw,
		})
	}
	return gen.ListBackups200JSONResponse{Archives: archives}, err
}

func (s *server) CreateBackup(ctx context.Context, _ gen.CreateBackupRequestObject) (gen.CreateBackupResponseObject, error) {
	body, err := s.enqueueBackup(ctx, false, false)
	return gen.CreateBackup202JSONResponse(body), err
}

func (s *server) ExportBackup(ctx context.Context, req gen.ExportBackupRequestObject) (gen.ExportBackupResponseObject, error) {
	body, err := s.enqueueBackup(ctx, true, req.Body.Sanitised)
	return gen.ExportBackup202JSONResponse(body), err
}

func (s *server) enqueueBackup(ctx context.Context, export, sanitised bool) (gen.BackupJob, error) {
	backend, err := s.backupBackend()
	if err != nil {
		return gen.BackupJob{}, err
	}
	id, err := backend.QueueBackup(ctx, export, sanitised)
	return queuedBackup(id), err
}

func queuedBackup(id int64) gen.BackupJob {
	return gen.BackupJob{Id: strconv.FormatInt(id, 10), State: "queued"}
}

func (s *server) ImportBackup(ctx context.Context, req gen.ImportBackupRequestObject) (gen.ImportBackupResponseObject, error) {
	backend, err := s.backupBackend()
	if err != nil {
		return nil, err
	}
	length, _ := ctx.Value(streamLengthKey{}).(int64)
	id, err := backend.QueueBackupImport(ctx, req.Body, length, req.Params.ConfirmSanitised != nil && *req.Params.ConfirmSanitised)
	return gen.ImportBackup202JSONResponse(queuedBackup(id)), err
}

func (s *server) GetBackupJob(ctx context.Context, req gen.GetBackupJobRequestObject) (gen.GetBackupJobResponseObject, error) {
	backend, err := s.backupBackend()
	if err != nil {
		return nil, err
	}
	id, err := strconv.ParseInt(req.BackupJobId, 10, 64)
	if err != nil || id < 1 {
		return nil, &Problem{Status: 404, Code: "not_found", Detail: "Backup job not found."}
	}
	status, err := backend.BackupJob(ctx, id)
	body := gen.BackupJob{Id: status.ID, State: gen.BackupJobState(status.State)}
	if status.Detail != "" {
		body.Detail = &status.Detail
	}
	if status.Code != "" {
		body.Code = &status.Code
	}
	return gen.GetBackupJob200JSONResponse(body), err
}

func (s *server) DownloadBackup(ctx context.Context, req gen.DownloadBackupRequestObject) (gen.DownloadBackupResponseObject, error) {
	backend, err := s.backupBackend()
	if err != nil {
		return nil, err
	}
	file, err := backend.OpenBackup(ctx, req.BackupName)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": req.BackupName})
	return gen.DownloadBackup200ApplicationoctetStreamResponse{
		Body: file, ContentLength: info.Size(), Headers: gen.DownloadBackup200ResponseHeaders{ContentDisposition: &disposition},
	}, nil
}

func (s *server) DeleteBackup(ctx context.Context, req gen.DeleteBackupRequestObject) (gen.DeleteBackupResponseObject, error) {
	backend, err := s.backupBackend()
	if err != nil {
		return nil, err
	}
	return gen.DeleteBackup204Response{}, backend.DeleteBackup(ctx, req.BackupName)
}

func (s *server) RestoreBackup(ctx context.Context, req gen.RestoreBackupRequestObject) (gen.RestoreBackupResponseObject, error) {
	backend, err := s.backupBackend()
	if err != nil {
		return nil, err
	}
	return gen.RestoreBackup204Response{}, backend.StageBackup(ctx, req.BackupName, deref(req.Body.Passphrase))
}
