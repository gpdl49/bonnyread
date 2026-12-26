package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// ImportListBackend manages import lists, their intents, exclusions and
// Title removal (02-domain-model.md §2.9, §2.13).
type ImportListBackend interface {
	ListImportListProviders(context.Context) ([]gen.ImportListProvider, error)
	ListImportLists(context.Context) ([]gen.ImportList, error)
	GetImportList(context.Context, int64) (gen.ImportList, error)
	CreateImportList(context.Context, gen.ImportListInput) (gen.ImportList, error)
	ReplaceImportList(context.Context, int64, gen.ImportListInput) (gen.ImportList, error)
	DeleteImportList(context.Context, int64) error
	QueueImportListSync(context.Context) (gen.ImportListSyncQueued, error)
	ListImportListIntents(context.Context, gen.ListImportListIntentsParams) ([]gen.Intent, error)
	DecideImportListIntent(ctx context.Context, id int64, approve bool, reason string) (gen.Intent, error)
	ListExclusions(context.Context) ([]gen.Exclusion, error)
	CreateExclusion(context.Context, gen.ExclusionInput) (gen.Exclusion, error)
	DeleteExclusion(context.Context, int64) error
	ListTitlesWithoutIntent(context.Context) ([]gen.LibraryTitleRef, error)
	RemoveLibraryTitle(context.Context, int64, gen.RemoveLibraryTitleParams) error
}

func (s *server) importListBackend() (ImportListBackend, error) {
	backend, ok := s.backend.(ImportListBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage import lists."}
	}
	return backend, nil
}

func (s *server) ListImportListProviders(ctx context.Context, _ gen.ListImportListProvidersRequestObject) (gen.ListImportListProvidersResponseObject, error) {
	backend, err := s.importListBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListImportListProviders(ctx)
	return gen.ListImportListProviders200JSONResponse(body), err
}

func (s *server) ListImportLists(ctx context.Context, _ gen.ListImportListsRequestObject) (gen.ListImportListsResponseObject, error) {
	backend, err := s.importListBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListImportLists(ctx)
	return gen.ListImportLists200JSONResponse(body), err
}

func (s *server) GetImportList(ctx context.Context, req gen.GetImportListRequestObject) (gen.GetImportListResponseObject, error) {
	backend, err := s.importListBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetImportList(ctx, req.ListId)
	return gen.GetImportList200JSONResponse(body), err
}

func (s *server) CreateImportList(ctx context.Context, req gen.CreateImportListRequestObject) (gen.CreateImportListResponseObject, error) {
	backend, err := s.importListBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.CreateImportList(ctx, *req.Body)
	return gen.CreateImportList201JSONResponse(body), err
}

func (s *server) ReplaceImportList(ctx context.Context, req gen.ReplaceImportListRequestObject) (gen.ReplaceImportListResponseObject, error) {
	backend, err := s.importListBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceImportList(ctx, req.ListId, *req.Body)
	return gen.ReplaceImportList200JSONResponse(body), err
}

func (s *server) DeleteImportList(ctx context.Context, req gen.DeleteImportListRequestObject) (gen.DeleteImportListResponseObject, error) {
	backend, err := s.importListBackend()
	if err != nil {
		return nil, err
	}
	return gen.DeleteImportList204Response{}, backend.DeleteImportList(ctx, req.ListId)
}

func (s *server) SyncImportLists(ctx context.Context, _ gen.SyncImportListsRequestObject) (gen.SyncImportListsResponseObject, error) {
	backend, err := s.importListBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.QueueImportListSync(ctx)
	return gen.SyncImportLists202JSONResponse(body), err
}

func (s *server) ListImportListIntents(ctx context.Context, req gen.ListImportListIntentsRequestObject) (gen.ListImportListIntentsResponseObject, error) {
	backend, err := s.importListBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListImportListIntents(ctx, req.Params)
	return gen.ListImportListIntents200JSONResponse(body), err
}

func (s *server) ApproveImportListIntent(ctx context.Context, req gen.ApproveImportListIntentRequestObject) (gen.ApproveImportListIntentResponseObject, error) {
	backend, err := s.importListBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.DecideImportListIntent(ctx, req.IntentId, true, "")
	return gen.ApproveImportListIntent200JSONResponse(body), err
}

func (s *server) DeclineImportListIntent(ctx context.Context, req gen.DeclineImportListIntentRequestObject) (gen.DeclineImportListIntentResponseObject, error) {
	backend, err := s.importListBackend()
	if err != nil {
		return nil, err
	}
	reason := ""
	if req.Body != nil && req.Body.Reason != nil {
		reason = *req.Body.Reason
	}
	body, err := backend.DecideImportListIntent(ctx, req.IntentId, false, reason)
	return gen.DeclineImportListIntent200JSONResponse(body), err
}

func (s *server) ListExclusions(ctx context.Context, _ gen.ListExclusionsRequestObject) (gen.ListExclusionsResponseObject, error) {
	backend, err := s.importListBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListExclusions(ctx)
	return gen.ListExclusions200JSONResponse(body), err
}

func (s *server) CreateExclusion(ctx context.Context, req gen.CreateExclusionRequestObject) (gen.CreateExclusionResponseObject, error) {
	backend, err := s.importListBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.CreateExclusion(ctx, *req.Body)
	return gen.CreateExclusion201JSONResponse(body), err
}

func (s *server) DeleteExclusion(ctx context.Context, req gen.DeleteExclusionRequestObject) (gen.DeleteExclusionResponseObject, error) {
	backend, err := s.importListBackend()
	if err != nil {
		return nil, err
	}
	return gen.DeleteExclusion204Response{}, backend.DeleteExclusion(ctx, req.ExclusionId)
}

func (s *server) ListTitlesWithoutIntent(ctx context.Context, _ gen.ListTitlesWithoutIntentRequestObject) (gen.ListTitlesWithoutIntentResponseObject, error) {
	backend, err := s.importListBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListTitlesWithoutIntent(ctx)
	return gen.ListTitlesWithoutIntent200JSONResponse(body), err
}

func (s *server) RemoveLibraryTitle(ctx context.Context, req gen.RemoveLibraryTitleRequestObject) (gen.RemoveLibraryTitleResponseObject, error) {
	backend, err := s.importListBackend()
	if err != nil {
		return nil, err
	}
	return gen.RemoveLibraryTitle204Response{}, backend.RemoveLibraryTitle(ctx, req.TitleId, req.Params)
}
