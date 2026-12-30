package api

import (
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/library/wanted"
)

func WantedProblem(err error) error {
	if refusal, ok := errors.AsType[*wanted.Problem](err); ok {
		return &Problem{Status: refusal.Status, Code: refusal.Code, Detail: refusal.Detail}
	}
	return err
}
