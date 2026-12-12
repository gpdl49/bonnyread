package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

func (s *server) ScanLibraryAdoption(ctx context.Context, _ gen.ScanLibraryAdoptionRequestObject) (gen.ScanLibraryAdoptionResponseObject, error) {
	return s.execute(ctx, Call{}, http.StatusOK, false, false)
}

func (s *server) ConfirmLibraryAdoption(ctx context.Context, req gen.ConfirmLibraryAdoptionRequestObject) (gen.ConfirmLibraryAdoptionResponseObject, error) {
	return s.execute(ctx, Call{Adoption: req.Body}, http.StatusOK, false, false)
}

func (s *server) PreviewSettings(ctx context.Context, req gen.PreviewSettingsRequestObject) (gen.PreviewSettingsResponseObject, error) {
	return s.execute(ctx, Call{SettingsSource: req.Source}, http.StatusOK, false, false)
}

func (r replyResponse) VisitScanLibraryAdoptionResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (r replyResponse) VisitConfirmLibraryAdoptionResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (r replyResponse) VisitPreviewSettingsResponse(w http.ResponseWriter) error {
	return r.write(w)
}
