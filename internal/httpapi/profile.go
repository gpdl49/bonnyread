package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// ProfileBackend serves quality profiles, custom formats, slot links and
// the blocklist (07-profiles §3.21, EVL-058). Versions become ETags; writes
// take the client's If-Match and return 412 `precondition_failed` on a
// mismatch.
type ProfileBackend interface {
	ListQualities(context.Context) (gen.Qualities, error)
	ListQualityProfiles(context.Context, gen.ListQualityProfilesParams) (gen.QualityProfiles, error)
	GetQualityProfile(context.Context, int64) (gen.QualityProfile, error)
	CreateQualityProfile(context.Context, gen.QualityProfileInput) (gen.QualityProfile, error)
	ReplaceQualityProfile(context.Context, int64, string, gen.QualityProfileInput) (gen.QualityProfile, error)
	DeleteQualityProfile(context.Context, int64, string) error
	ListCustomFormats(context.Context) (gen.CustomFormats, error)
	GetCustomFormat(context.Context, int64) (gen.CustomFormat, error)
	CreateCustomFormat(context.Context, gen.CustomFormatInput) (gen.CustomFormat, error)
	ReplaceCustomFormat(context.Context, int64, string, gen.CustomFormatInput) (gen.CustomFormat, error)
	DeleteCustomFormat(context.Context, int64, string) error
	ListSlotProfiles(context.Context) (gen.SlotProfiles, error)
	ReplaceSlotProfile(context.Context, string, gen.SlotProfileInput) (gen.SlotProfile, error)
	ListTVSlotProfiles(context.Context) (gen.TVSlotProfiles, error)
	ReplaceTVSlotProfile(context.Context, string, gen.SlotProfileInput) (gen.TVSlotProfile, error)
	ListBlocklist(context.Context, gen.ListBlocklistParams) (gen.BlocklistPage, error)
	DeleteBlocklistEntry(context.Context, int64) error
}

func (s *server) profileBackend() (ProfileBackend, error) {
	backend, ok := s.backend.(ProfileBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage quality profiles."}
	}
	return backend, nil
}

func (s *server) ListQualities(ctx context.Context, _ gen.ListQualitiesRequestObject) (gen.ListQualitiesResponseObject, error) {
	backend, err := s.profileBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListQualities(ctx)
	return gen.ListQualities200JSONResponse(body), err
}

func (s *server) ListQualityProfiles(ctx context.Context, req gen.ListQualityProfilesRequestObject) (gen.ListQualityProfilesResponseObject, error) {
	backend, err := s.profileBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListQualityProfiles(ctx, req.Params)
	return gen.ListQualityProfiles200JSONResponse(body), err
}

func (s *server) GetQualityProfile(ctx context.Context, req gen.GetQualityProfileRequestObject) (gen.GetQualityProfileResponseObject, error) {
	backend, err := s.profileBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetQualityProfile(ctx, req.ProfileId)
	tag := NamingETag(body.Version)
	return gen.GetQualityProfile200JSONResponse{Body: body, Headers: gen.GetQualityProfile200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) CreateQualityProfile(ctx context.Context, req gen.CreateQualityProfileRequestObject) (gen.CreateQualityProfileResponseObject, error) {
	backend, err := s.profileBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.CreateQualityProfile(ctx, *req.Body)
	tag := NamingETag(body.Version)
	return gen.CreateQualityProfile201JSONResponse{Body: body, Headers: gen.CreateQualityProfile201ResponseHeaders{ETag: &tag}}, err
}

func (s *server) ReplaceQualityProfile(ctx context.Context, req gen.ReplaceQualityProfileRequestObject) (gen.ReplaceQualityProfileResponseObject, error) {
	backend, err := s.profileBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceQualityProfile(ctx, req.ProfileId, req.Params.IfMatch, *req.Body)
	tag := NamingETag(body.Version)
	return gen.ReplaceQualityProfile200JSONResponse{Body: body, Headers: gen.ReplaceQualityProfile200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) DeleteQualityProfile(ctx context.Context, req gen.DeleteQualityProfileRequestObject) (gen.DeleteQualityProfileResponseObject, error) {
	backend, err := s.profileBackend()
	if err != nil {
		return nil, err
	}
	return gen.DeleteQualityProfile204Response{}, backend.DeleteQualityProfile(ctx, req.ProfileId, req.Params.IfMatch)
}

func (s *server) ListCustomFormats(ctx context.Context, _ gen.ListCustomFormatsRequestObject) (gen.ListCustomFormatsResponseObject, error) {
	backend, err := s.profileBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListCustomFormats(ctx)
	return gen.ListCustomFormats200JSONResponse(body), err
}

func (s *server) GetCustomFormat(ctx context.Context, req gen.GetCustomFormatRequestObject) (gen.GetCustomFormatResponseObject, error) {
	backend, err := s.profileBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetCustomFormat(ctx, req.FormatId)
	tag := NamingETag(body.Version)
	return gen.GetCustomFormat200JSONResponse{Body: body, Headers: gen.GetCustomFormat200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) CreateCustomFormat(ctx context.Context, req gen.CreateCustomFormatRequestObject) (gen.CreateCustomFormatResponseObject, error) {
	backend, err := s.profileBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.CreateCustomFormat(ctx, *req.Body)
	tag := NamingETag(body.Version)
	return gen.CreateCustomFormat201JSONResponse{Body: body, Headers: gen.CreateCustomFormat201ResponseHeaders{ETag: &tag}}, err
}

func (s *server) ReplaceCustomFormat(ctx context.Context, req gen.ReplaceCustomFormatRequestObject) (gen.ReplaceCustomFormatResponseObject, error) {
	backend, err := s.profileBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceCustomFormat(ctx, req.FormatId, req.Params.IfMatch, *req.Body)
	tag := NamingETag(body.Version)
	return gen.ReplaceCustomFormat200JSONResponse{Body: body, Headers: gen.ReplaceCustomFormat200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) DeleteCustomFormat(ctx context.Context, req gen.DeleteCustomFormatRequestObject) (gen.DeleteCustomFormatResponseObject, error) {
	backend, err := s.profileBackend()
	if err != nil {
		return nil, err
	}
	return gen.DeleteCustomFormat204Response{}, backend.DeleteCustomFormat(ctx, req.FormatId, req.Params.IfMatch)
}

func (s *server) ListSlotProfiles(ctx context.Context, _ gen.ListSlotProfilesRequestObject) (gen.ListSlotProfilesResponseObject, error) {
	backend, err := s.profileBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListSlotProfiles(ctx)
	return gen.ListSlotProfiles200JSONResponse(body), err
}

func (s *server) ReplaceSlotProfile(ctx context.Context, req gen.ReplaceSlotProfileRequestObject) (gen.ReplaceSlotProfileResponseObject, error) {
	backend, err := s.profileBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceSlotProfile(ctx, req.Slot, *req.Body)
	return gen.ReplaceSlotProfile200JSONResponse(body), err
}

func (s *server) ListTVSlotProfiles(ctx context.Context, _ gen.ListTVSlotProfilesRequestObject) (gen.ListTVSlotProfilesResponseObject, error) {
	backend, err := s.profileBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListTVSlotProfiles(ctx)
	return gen.ListTVSlotProfiles200JSONResponse(body), err
}

func (s *server) ReplaceTVSlotProfile(ctx context.Context, req gen.ReplaceTVSlotProfileRequestObject) (gen.ReplaceTVSlotProfileResponseObject, error) {
	backend, err := s.profileBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceTVSlotProfile(ctx, req.SlotDefinitionId, *req.Body)
	return gen.ReplaceTVSlotProfile200JSONResponse(body), err
}

func (s *server) ListBlocklist(ctx context.Context, req gen.ListBlocklistRequestObject) (gen.ListBlocklistResponseObject, error) {
	backend, err := s.profileBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListBlocklist(ctx, req.Params)
	return gen.ListBlocklist200JSONResponse(body), err
}

func (s *server) DeleteBlocklistEntry(ctx context.Context, req gen.DeleteBlocklistEntryRequestObject) (gen.DeleteBlocklistEntryResponseObject, error) {
	backend, err := s.profileBackend()
	if err != nil {
		return nil, err
	}
	return gen.DeleteBlocklistEntry204Response{}, backend.DeleteBlocklistEntry(ctx, req.EntryId)
}
