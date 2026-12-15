package httpapi

import (
	"context"
	"errors"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

func (s *server) ListUsers(ctx context.Context, _ gen.ListUsersRequestObject) (gen.ListUsersResponseObject, error) {
	backend, err := s.identity()
	if err != nil {
		return nil, err
	}
	users, err := backend.ListUsers(ctx)
	return gen.ListUsers200JSONResponse{Items: users}, err
}

func (s *server) CreateUser(ctx context.Context, req gen.CreateUserRequestObject) (gen.CreateUserResponseObject, error) {
	backend, err := s.identity()
	if err != nil {
		return nil, err
	}
	body, err := backend.CreateUser(ctx, *req.Body)
	return gen.CreateUser201JSONResponse(body), err
}

func (s *server) DisableUser(ctx context.Context, req gen.DisableUserRequestObject) (gen.DisableUserResponseObject, error) {
	backend, err := s.identity()
	if err != nil {
		return nil, err
	}
	body, err := backend.DisableUser(s.withStreamCloser(ctx), req.UserId.String())
	return gen.DisableUser200JSONResponse(body), err
}

func (s *server) EnableUser(ctx context.Context, req gen.EnableUserRequestObject) (gen.EnableUserResponseObject, error) {
	backend, err := s.identity()
	if err != nil {
		return nil, err
	}
	body, err := backend.EnableUser(s.withStreamCloser(ctx), req.UserId.String())
	return gen.EnableUser200JSONResponse(body), err
}

func (s *server) SetUserPassword(ctx context.Context, req gen.SetUserPasswordRequestObject) (gen.SetUserPasswordResponseObject, error) {
	backend, err := s.identity()
	if err != nil {
		return nil, err
	}
	if err := backend.SetUserPassword(s.withStreamCloser(ctx), req.UserId.String(), deref(req.Body.Password)); err != nil {
		return nil, err
	}
	return gen.SetUserPassword204Response{}, nil
}

// ChangePassword verifies the current password; a wrong one returns 422 and
// counts towards login throttling, which the backend applies (IAM-058).
func (s *server) ChangePassword(ctx context.Context, req gen.ChangePasswordRequestObject) (gen.ChangePasswordResponseObject, error) {
	backend, err := s.identity()
	if err != nil {
		return nil, err
	}
	err = backend.ChangePassword(s.withStreamCloser(ctx), deref(req.Body.CurrentPassword), deref(req.Body.NewPassword))
	if err != nil {
		return nil, err
	}
	return gen.ChangePassword204Response{}, nil
}

// codeCheck applies the backend's sign-in limiter around a TOTP or recovery
// code check by a signed-in user (IAM-058): a blocked caller gets 429, and a
// rejected code (422 validation_failed) counts as a failure.
func (s *server) codeCheck(ctx context.Context, backend IdentityBackend, check func(context.Context) error) error {
	if err := backend.ThrottleCodeCheck(ctx); err != nil {
		return err
	}
	err := check(s.withStreamCloser(ctx))
	var p *Problem
	if errors.As(err, &p) && p != nil && p.Status == 422 && p.Code == "validation_failed" {
		if failed := backend.CodeCheckFailed(ctx); failed != nil {
			return failed
		}
	}
	return err
}
