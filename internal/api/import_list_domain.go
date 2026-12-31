package api

import (
	"errors"
	"net/http"

	librarylists "github.com/gpdl49/bonnyread/internal/domain/library/lists"
	libraryrepo "github.com/gpdl49/bonnyread/internal/domain/library/repo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// importListProblem maps store errors of the import-list area to problems.
func ImportListProblem(err error) error {
	if refusal, ok := errors.AsType[*librarylists.Problem](err); ok {
		return &Problem{Status: refusal.Status, Code: refusal.Code, Detail: refusal.Detail}
	}
	operation, ok := errors.AsType[*librarylists.OperationError](err)
	if !ok {
		return err
	}
	detail := operation.NotFoundDetail
	err = operation.Cause
	switch {
	case err == nil:
		return nil
	case ent.IsNotFound(err):
		return &Problem{Status: http.StatusNotFound, Code: "not_found", Detail: detail}
	case errors.Is(err, libraryrepo.ErrImportListInvalid):
		return &Problem{Status: http.StatusUnprocessableEntity, Code: "import_list_invalid", Detail: err.Error()}
	case errors.Is(err, libraryrepo.ErrExclusionInvalid):
		return &Problem{Status: http.StatusUnprocessableEntity, Code: "exclusion_invalid", Detail: err.Error()}
	case errors.Is(err, libraryrepo.ErrExclusionExists):
		return &Problem{Status: http.StatusConflict, Code: "exclusion_exists", Detail: "An exclusion with this key already exists."}
	case errors.Is(err, libraryrepo.ErrIntentStateConflict), errors.Is(err, model.ErrTransition):
		return &Problem{Status: http.StatusConflict, Code: "intent_state_conflict", Detail: "The intent is no longer pending."}
	case errors.Is(err, libraryrepo.ErrFileDeletionUnsupported):
		return &Problem{Status: http.StatusConflict, Code: "file_deletion_unsupported", Detail: "Removing files from disk is not supported yet; keep the files."}
	case errors.Is(err, libraryrepo.ErrTitleInUse):
		return &Problem{Status: http.StatusConflict, Code: "title_in_use", Detail: "A library import is still in progress for this title. Try again after it settles."}
	case ent.IsConstraintError(err):
		return &Problem{Status: http.StatusConflict, Code: "conflict", Detail: "The change conflicts with an existing row."}
	}
	return err
}
