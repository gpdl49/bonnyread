package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// DelayBackend serves delay profiles, slot delay links (EVL-073, PRF-073)
// and the automatic grab decisions of a movie (EVL-099, EVL-100). Versions
// become ETags; writes take the client's If-Match and return 412
// `precondition_failed` on a mismatch.
type DelayBackend interface {
	ListDelayProfiles(context.Context) (gen.DelayProfiles, error)
	GetDelayProfile(context.Context, int64) (gen.DelayProfile, error)
	CreateDelayProfile(context.Context, gen.DelayProfileInput) (gen.DelayProfile, error)
	ReplaceDelayProfile(context.Context, int64, string, gen.DelayProfileInput) (gen.DelayProfile, error)
	DeleteDelayProfile(context.Context, int64, string) error
	ListDelaySlots(context.Context) (gen.DelaySlots, error)
	ReplaceDelaySlot(context.Context, string, gen.DelaySlotInput) (gen.DelaySlot, error)
	ListGrabDecisions(context.Context, string) (gen.GrabDecisions, error)
}

func (s *server) delayBackend() (DelayBackend, error) {
	backend, ok := s.backend.(DelayBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage delay profiles."}
	}
	return backend, nil
}

func (s *server) ListDelayProfiles(ctx context.Context, _ gen.ListDelayProfilesRequestObject) (gen.ListDelayProfilesResponseObject, error) {
	backend, err := s.delayBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListDelayProfiles(ctx)
	return gen.ListDelayProfiles200JSONResponse(body), err
}

func (s *server) GetDelayProfile(ctx context.Context, req gen.GetDelayProfileRequestObject) (gen.GetDelayProfileResponseObject, error) {
	backend, err := s.delayBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetDelayProfile(ctx, req.DelayProfileId)
	tag := NamingETag(body.Version)
	return gen.GetDelayProfile200JSONResponse{Body: body, Headers: gen.GetDelayProfile200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) CreateDelayProfile(ctx context.Context, req gen.CreateDelayProfileRequestObject) (gen.CreateDelayProfileResponseObject, error) {
	backend, err := s.delayBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.CreateDelayProfile(ctx, *req.Body)
	tag := NamingETag(body.Version)
	return gen.CreateDelayProfile201JSONResponse{Body: body, Headers: gen.CreateDelayProfile201ResponseHeaders{ETag: &tag}}, err
}

func (s *server) ReplaceDelayProfile(ctx context.Context, req gen.ReplaceDelayProfileRequestObject) (gen.ReplaceDelayProfileResponseObject, error) {
	backend, err := s.delayBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceDelayProfile(ctx, req.DelayProfileId, req.Params.IfMatch, *req.Body)
	tag := NamingETag(body.Version)
	return gen.ReplaceDelayProfile200JSONResponse{Body: body, Headers: gen.ReplaceDelayProfile200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) DeleteDelayProfile(ctx context.Context, req gen.DeleteDelayProfileRequestObject) (gen.DeleteDelayProfileResponseObject, error) {
	backend, err := s.delayBackend()
	if err != nil {
		return nil, err
	}
	return gen.DeleteDelayProfile204Response{}, backend.DeleteDelayProfile(ctx, req.DelayProfileId, req.Params.IfMatch)
}

func (s *server) ListDelaySlots(ctx context.Context, _ gen.ListDelaySlotsRequestObject) (gen.ListDelaySlotsResponseObject, error) {
	backend, err := s.delayBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListDelaySlots(ctx)
	return gen.ListDelaySlots200JSONResponse(body), err
}

func (s *server) ReplaceDelaySlot(ctx context.Context, req gen.ReplaceDelaySlotRequestObject) (gen.ReplaceDelaySlotResponseObject, error) {
	backend, err := s.delayBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceDelaySlot(ctx, req.Slot, *req.Body)
	return gen.ReplaceDelaySlot200JSONResponse(body), err
}

func (s *server) ListGrabDecisions(ctx context.Context, req gen.ListGrabDecisionsRequestObject) (gen.ListGrabDecisionsResponseObject, error) {
	backend, err := s.delayBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListGrabDecisions(ctx, req.ItemId)
	return gen.ListGrabDecisions200JSONResponse(body), err
}
