package httpapi

import (
	"context"
	"net/http"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// ProfileEntityBackend serves PCD profile entities: reads with provenance and
// local-layer edits, resets and conflict resolutions (07-profiles §3.6,
// §3.7, PRF-107). The entity revision is the ETag; every write takes the
// client's If-Match as the revision it was prepared against and returns 412
// `precondition_failed` when the entity moved on.
type ProfileEntityBackend interface {
	GetProfileEntity(ctx context.Context, id int64) (gen.ProfileEntity, error)
	ReplaceProfileEntity(ctx context.Context, id int64, ifMatch string, input gen.ProfileEntityInput) (gen.ProfileEntityWrite, error)
	ResetProfileEntity(ctx context.Context, id int64, ifMatch string, input gen.ProfileEntityResetInput) (gen.ProfileEntityWrite, error)
	ResolveProfileEntityConflicts(ctx context.Context, id int64, ifMatch string, input gen.ProfileConflictResolutionInput) (gen.ProfileEntityWrite, error)
}

// ProfileEntityETag is the ETag of a PCD entity revision.
func ProfileEntityETag(revision int64) string {
	return strconv.Quote(strconv.FormatInt(revision, 10))
}

// ParseProfileEntityETag returns the revision an If-Match value names, or 0
// when it names none.
func ParseProfileEntityETag(tag string) int64 {
	unquoted, err := strconv.Unquote(tag)
	if err != nil {
		return 0
	}
	revision, err := strconv.ParseInt(unquoted, 10, 64)
	if err != nil || revision <= 0 || ProfileEntityETag(revision) != tag {
		return 0
	}
	return revision
}

func (s *server) profileEntityBackend() (ProfileEntityBackend, error) {
	backend, ok := s.backend.(ProfileEntityBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage profile databases."}
	}
	return backend, nil
}

func (s *server) GetProfileEntity(ctx context.Context, req gen.GetProfileEntityRequestObject) (gen.GetProfileEntityResponseObject, error) {
	backend, err := s.profileEntityBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetProfileEntity(ctx, req.EntityId)
	tag := ProfileEntityETag(body.Revision)
	return gen.GetProfileEntity200JSONResponse{Body: body, Headers: gen.GetProfileEntity200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) ReplaceProfileEntity(ctx context.Context, req gen.ReplaceProfileEntityRequestObject) (gen.ReplaceProfileEntityResponseObject, error) {
	backend, err := s.profileEntityBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceProfileEntity(ctx, req.EntityId, req.Params.IfMatch, *req.Body)
	tag := ProfileEntityETag(body.Entity.Revision)
	return gen.ReplaceProfileEntity200JSONResponse{Body: body, Headers: gen.ReplaceProfileEntity200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) ResetProfileEntity(ctx context.Context, req gen.ResetProfileEntityRequestObject) (gen.ResetProfileEntityResponseObject, error) {
	backend, err := s.profileEntityBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ResetProfileEntity(ctx, req.EntityId, req.Params.IfMatch, *req.Body)
	tag := ProfileEntityETag(body.Entity.Revision)
	return gen.ResetProfileEntity200JSONResponse{Body: body, Headers: gen.ResetProfileEntity200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) ResolveProfileEntityConflicts(ctx context.Context, req gen.ResolveProfileEntityConflictsRequestObject) (gen.ResolveProfileEntityConflictsResponseObject, error) {
	backend, err := s.profileEntityBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ResolveProfileEntityConflicts(ctx, req.EntityId, req.Params.IfMatch, *req.Body)
	tag := ProfileEntityETag(body.Entity.Revision)
	return gen.ResolveProfileEntityConflicts200JSONResponse{Body: body, Headers: gen.ResolveProfileEntityConflicts200ResponseHeaders{ETag: &tag}}, err
}
