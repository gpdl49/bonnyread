package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// ProfileDatabaseBackend links PCD git repositories and runs their git
// lifecycle (07-profiles §3.2, PRF-012, PRF-103, PRF-107): link, settings,
// queued pulls and checks, and the pull records.
type ProfileDatabaseBackend interface {
	LinkProfileDatabase(ctx context.Context, input gen.ProfileDatabaseLinkInput) (gen.ProfileDatabase, error)
	GetProfileDatabase(ctx context.Context, id int64) (gen.ProfileDatabase, error)
	UpdateProfileDatabase(ctx context.Context, id int64, input gen.ProfileDatabaseSettingsInput) (gen.ProfileDatabase, error)
	UnlinkProfileDatabase(ctx context.Context, id int64, moveInUse bool) (gen.ProfileDatabaseUnlinkResult, error)
	PullProfileDatabase(ctx context.Context, id int64, input gen.ProfileDatabasePullInput) (gen.ProfileDatabase, error)
	CheckProfileDatabase(ctx context.Context, id int64) (gen.ProfileDatabase, error)
	ListProfileDatabasePulls(ctx context.Context, id int64, params gen.ListProfileDatabasePullsParams) (gen.ProfileDatabasePullPage, error)
}

func (s *server) profileDatabaseBackend() (ProfileDatabaseBackend, error) {
	backend, ok := s.backend.(ProfileDatabaseBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage profile databases."}
	}
	return backend, nil
}

func (s *server) LinkProfileDatabase(ctx context.Context, req gen.LinkProfileDatabaseRequestObject) (gen.LinkProfileDatabaseResponseObject, error) {
	backend, err := s.profileDatabaseBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.LinkProfileDatabase(ctx, *req.Body)
	return gen.LinkProfileDatabase201JSONResponse(body), err
}

func (s *server) GetProfileDatabase(ctx context.Context, req gen.GetProfileDatabaseRequestObject) (gen.GetProfileDatabaseResponseObject, error) {
	backend, err := s.profileDatabaseBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetProfileDatabase(ctx, req.DatabaseId)
	return gen.GetProfileDatabase200JSONResponse(body), err
}

func (s *server) UpdateProfileDatabase(ctx context.Context, req gen.UpdateProfileDatabaseRequestObject) (gen.UpdateProfileDatabaseResponseObject, error) {
	backend, err := s.profileDatabaseBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.UpdateProfileDatabase(ctx, req.DatabaseId, *req.Body)
	return gen.UpdateProfileDatabase200JSONResponse(body), err
}

func (s *server) PullProfileDatabase(ctx context.Context, req gen.PullProfileDatabaseRequestObject) (gen.PullProfileDatabaseResponseObject, error) {
	backend, err := s.profileDatabaseBackend()
	if err != nil {
		return nil, err
	}
	var input gen.ProfileDatabasePullInput
	if req.Body != nil {
		input = *req.Body
	}
	body, err := backend.PullProfileDatabase(ctx, req.DatabaseId, input)
	return gen.PullProfileDatabase202JSONResponse(body), err
}

func (s *server) CheckProfileDatabase(ctx context.Context, req gen.CheckProfileDatabaseRequestObject) (gen.CheckProfileDatabaseResponseObject, error) {
	backend, err := s.profileDatabaseBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.CheckProfileDatabase(ctx, req.DatabaseId)
	return gen.CheckProfileDatabase202JSONResponse(body), err
}

func (s *server) ListProfileDatabasePulls(ctx context.Context, req gen.ListProfileDatabasePullsRequestObject) (gen.ListProfileDatabasePullsResponseObject, error) {
	backend, err := s.profileDatabaseBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListProfileDatabasePulls(ctx, req.DatabaseId, req.Params)
	return gen.ListProfileDatabasePulls200JSONResponse(body), err
}

// ProfileDatabaseEventBackend lists a database's events (07-profiles §4
// PcdEvent).
type ProfileDatabaseEventBackend interface {
	ListProfileDatabaseEvents(ctx context.Context, id int64, params gen.ListProfileDatabaseEventsParams) (gen.ProfileDatabaseEventPage, error)
}

func (s *server) ListProfileDatabaseEvents(ctx context.Context, req gen.ListProfileDatabaseEventsRequestObject) (gen.ListProfileDatabaseEventsResponseObject, error) {
	backend, ok := s.backend.(ProfileDatabaseEventBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage profile databases."}
	}
	body, err := backend.ListProfileDatabaseEvents(ctx, req.DatabaseId, req.Params)
	return gen.ListProfileDatabaseEvents200JSONResponse(body), err
}

// ProfileDatabasePreviewBackend returns or queues a database's update
// preview (07-profiles PRF-094).
type ProfileDatabasePreviewBackend interface {
	GetProfileDatabaseUpdatePreview(ctx context.Context, id int64, commit string) (gen.ProfileDatabaseUpdatePreview, error)
}

func (s *server) GetProfileDatabaseUpdatePreview(ctx context.Context, req gen.GetProfileDatabaseUpdatePreviewRequestObject) (gen.GetProfileDatabaseUpdatePreviewResponseObject, error) {
	backend, ok := s.backend.(ProfileDatabasePreviewBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage profile databases."}
	}
	commit := ""
	if req.Params.Commit != nil {
		commit = *req.Params.Commit
	}
	body, err := backend.GetProfileDatabaseUpdatePreview(ctx, req.DatabaseId, commit)
	return gen.GetProfileDatabaseUpdatePreview200JSONResponse(body), err
}

func (s *server) UnlinkProfileDatabase(ctx context.Context, req gen.UnlinkProfileDatabaseRequestObject) (gen.UnlinkProfileDatabaseResponseObject, error) {
	backend, err := s.profileDatabaseBackend()
	if err != nil {
		return nil, err
	}
	move := req.Params.MoveInUse != nil && *req.Params.MoveInUse
	body, err := backend.UnlinkProfileDatabase(ctx, req.DatabaseId, move)
	return gen.UnlinkProfileDatabase200JSONResponse(body), err
}
