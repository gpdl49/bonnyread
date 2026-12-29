package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

// MediaServerBackend serves media-server sign-in and its administration
// (IAM-040–IAM-043, F3).
type MediaServerBackend interface {
	// SignInWithMediaServer verifies the Plex token or Jellyfin/Emby
	// password and signs the user in. Refusals are problems with codes
	// not_found, no_server_access, not_provisioned, disabled,
	// invalid_credentials or provider_unavailable.
	SignInWithMediaServer(ctx context.Context, serverID string, input gen.MediaServerSignIn) (identity.LoginSession, error)
	// LinkMediaServer links the verified media-server identity to the
	// signed-in user (IAM-011).
	LinkMediaServer(ctx context.Context, serverID string, input gen.MediaServerSignIn) error
	ListMediaServers(ctx context.Context) (gen.MediaServers, error)
	CreateMediaServer(ctx context.Context, input gen.MediaServerInput) (gen.MediaServer, error)
	ReplaceMediaServer(ctx context.Context, id string, input gen.MediaServerInput) (gen.MediaServer, error)
	DeleteMediaServer(ctx context.Context, id string) error
}

func (s *server) mediaServers() (MediaServerBackend, error) {
	backend, ok := s.backend.(MediaServerBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotFound, Code: "not_found", Detail: "Media-server sign-in is unavailable."}
	}
	return backend, nil
}

// checkMediaServerSignIn requires exactly one of a Plex token and a
// username, before the backend is reached.
func checkMediaServerSignIn(input gen.MediaServerSignIn) error {
	if (deref(input.PlexToken) == "") == (strings.TrimSpace(deref(input.Username)) == "") {
		return &Problem{Status: 422, Code: "validation_failed", Detail: "Send either a Plex token or a username and password."}
	}
	return nil
}

func (s *server) SignInWithMediaServer(ctx context.Context, req gen.SignInWithMediaServerRequestObject) (gen.SignInWithMediaServerResponseObject, error) {
	backend, err := s.mediaServers()
	if err != nil {
		return nil, err
	}
	if err := checkMediaServerSignIn(*req.Body); err != nil {
		return nil, err
	}
	session, err := backend.SignInWithMediaServer(ctx, req.ServerId.String(), *req.Body)
	if err != nil {
		return nil, err
	}
	if session.Step == identity.LoginStepTOTP {
		return nil, errors.New("backend returned a TOTP challenge for a media-server sign-in")
	}
	value, err := s.sessionCookie(ctx, session)
	if err != nil {
		return nil, err
	}
	if session.Step == identity.LoginStepEnrolTOTP {
		return gen.SignInWithMediaServer200JSONResponse{Body: gen.LoginStep{Step: gen.LoginStepStepEnrolTotp},
			Headers: gen.SignInWithMediaServer200ResponseHeaders{SetCookie: &value}}, nil
	}
	return gen.SignInWithMediaServer204Response{Headers: gen.SignInWithMediaServer204ResponseHeaders{SetCookie: &value}}, nil
}

func (s *server) LinkMediaServerIdentity(ctx context.Context, req gen.LinkMediaServerIdentityRequestObject) (gen.LinkMediaServerIdentityResponseObject, error) {
	backend, err := s.mediaServers()
	if err != nil {
		return nil, err
	}
	if err := checkMediaServerSignIn(*req.Body); err != nil {
		return nil, err
	}
	if err := backend.LinkMediaServer(ctx, req.ServerId.String(), *req.Body); err != nil {
		return nil, err
	}
	return gen.LinkMediaServerIdentity204Response{}, nil
}

func (s *server) ListMediaServers(ctx context.Context, _ gen.ListMediaServersRequestObject) (gen.ListMediaServersResponseObject, error) {
	backend, err := s.mediaServers()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListMediaServers(ctx)
	return gen.ListMediaServers200JSONResponse(body), err
}

func (s *server) CreateMediaServer(ctx context.Context, req gen.CreateMediaServerRequestObject) (gen.CreateMediaServerResponseObject, error) {
	backend, err := s.mediaServers()
	if err != nil {
		return nil, err
	}
	body, err := backend.CreateMediaServer(ctx, trimMediaServerInput(*req.Body))
	return gen.CreateMediaServer201JSONResponse(body), err
}

func (s *server) ReplaceMediaServer(ctx context.Context, req gen.ReplaceMediaServerRequestObject) (gen.ReplaceMediaServerResponseObject, error) {
	backend, err := s.mediaServers()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceMediaServer(ctx, req.ServerId.String(), trimMediaServerInput(*req.Body))
	return gen.ReplaceMediaServer200JSONResponse(body), err
}

func (s *server) DeleteMediaServer(ctx context.Context, req gen.DeleteMediaServerRequestObject) (gen.DeleteMediaServerResponseObject, error) {
	backend, err := s.mediaServers()
	if err != nil {
		return nil, err
	}
	if err := backend.DeleteMediaServer(ctx, req.ServerId.String()); err != nil {
		return nil, err
	}
	return gen.DeleteMediaServer204Response{}, nil
}

func trimMediaServerInput(input gen.MediaServerInput) gen.MediaServerInput {
	input.Name, input.Url = strings.TrimSpace(input.Name), strings.TrimSpace(input.Url)
	if input.MachineIdentifier != nil {
		trimmed := strings.TrimSpace(*input.MachineIdentifier)
		input.MachineIdentifier = &trimmed
	}
	return input
}
