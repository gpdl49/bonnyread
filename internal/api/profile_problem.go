package api

import (
	"errors"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"
)

// ProfileProblem projects a typed profile policy refusal onto its wire code.
func ProfileProblem(err error) error {
	var refusal *profiles.Error
	if !errors.As(err, &refusal) {
		return err
	}
	status := http.StatusUnprocessableEntity
	switch refusal.Code {
	case "not_found":
		status = http.StatusNotFound
	case "conflict", "profile_in_use", "profile_entity_unsupported":
		status = http.StatusConflict
	case "precondition_failed":
		status = http.StatusPreconditionFailed
	}
	return &Problem{Status: status, Code: refusal.Code, Detail: refusal.Detail}
}
