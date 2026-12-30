package api

import (
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/importing"
)

func ImportProblem(err error) error {
	if refusal, ok := errors.AsType[*importing.Problem](err); ok {
		return &Problem{Status: refusal.Status, Code: refusal.Code, Detail: refusal.Detail}
	}
	return err
}
