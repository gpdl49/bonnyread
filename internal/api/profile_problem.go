package api

import (
	"errors"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"
)

// ProfileProblem projects a typed profile policy refusal onto its wire code.
func ProfileProblem(err error) error {
	switch {
	case errors.Is(err, profiles.ErrExtensionUnsupported):
		return &Problem{Status: http.StatusConflict, Code: "profile_database_unsupported", Detail: err.Error()}
	case errors.Is(err, profiles.ErrExtensionToken):
		return &Problem{Status: http.StatusUnprocessableEntity, Code: "token_required", Detail: err.Error()}
	case errors.Is(err, profiles.ErrExtensionDeclared):
		return &Problem{Status: http.StatusConflict, Code: "extension_already_declared", Detail: err.Error()}
	}
	var refusal *profiles.Error
	if !errors.As(err, &refusal) {
		return err
	}
	status := http.StatusUnprocessableEntity
	switch refusal.Code {
	case "not_found":
		status = http.StatusNotFound
	case "conflict", "profile_in_use", "profile_entity_unsupported", "profile_database_unsupported", "repository_not_empty":
		status = http.StatusConflict
	case "repository_unavailable", "publish_unknown", "publish_failed":
		status = http.StatusBadGateway
	case "precondition_failed":
		status = http.StatusPreconditionFailed
	}
	return &Problem{Status: status, Code: refusal.Code, Detail: refusal.Detail}
}
