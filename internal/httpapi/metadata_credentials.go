package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// metadataCredentialBackend manages metadata source credentials (MET-085,
// MET-086). Secrets are write-only: no method returns a value.
type metadataCredentialBackend interface {
	ListMetadataCredentials(context.Context) (gen.MetadataCredentials, error)
	ReplaceMetadataCredential(ctx context.Context, source gen.MetadataCredentialSource, kind MetadataCredentialKind, secret string) (gen.MetadataSourceCredentials, error)
	DeleteMetadataCredential(ctx context.Context, source gen.MetadataCredentialSource, kind MetadataCredentialKind) error
	// TestMetadataCredential checks the credential in use against the
	// source (MET-091). Sources without a test return a 501 Problem.
	TestMetadataCredential(ctx context.Context, source gen.MetadataCredentialSource) (gen.MetadataCredentialTest, error)
}

// MetadataCredentialKind names the operator-set credential an operation
// changes.
type MetadataCredentialKind string

const (
	MetadataAPIKey MetadataCredentialKind = "api_key"
	MetadataPIN    MetadataCredentialKind = "pin"
)

func (s *server) metadataCredentialBackend() (metadataCredentialBackend, error) {
	backend, ok := s.backend.(metadataCredentialBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "Metadata credentials are unavailable."}
	}
	return backend, nil
}

func (s *server) ListMetadataCredentials(ctx context.Context, _ gen.ListMetadataCredentialsRequestObject) (gen.ListMetadataCredentialsResponseObject, error) {
	backend, err := s.metadataCredentialBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListMetadataCredentials(ctx)
	return gen.ListMetadataCredentials200JSONResponse(body), err
}

func (s *server) ReplaceMetadataApiKey(ctx context.Context, req gen.ReplaceMetadataApiKeyRequestObject) (gen.ReplaceMetadataApiKeyResponseObject, error) {
	backend, err := s.metadataCredentialBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceMetadataCredential(ctx, req.Source, MetadataAPIKey, secretValue(req.Body.Secret))
	return gen.ReplaceMetadataApiKey200JSONResponse(body), err
}

func (s *server) DeleteMetadataApiKey(ctx context.Context, req gen.DeleteMetadataApiKeyRequestObject) (gen.DeleteMetadataApiKeyResponseObject, error) {
	backend, err := s.metadataCredentialBackend()
	if err != nil {
		return nil, err
	}
	return gen.DeleteMetadataApiKey204Response{}, backend.DeleteMetadataCredential(ctx, req.Source, MetadataAPIKey)
}

func (s *server) ReplaceMetadataPin(ctx context.Context, req gen.ReplaceMetadataPinRequestObject) (gen.ReplaceMetadataPinResponseObject, error) {
	backend, err := s.metadataCredentialBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceMetadataCredential(ctx, req.Source, MetadataPIN, secretValue(req.Body.Secret))
	return gen.ReplaceMetadataPin200JSONResponse(body), err
}

func (s *server) DeleteMetadataPin(ctx context.Context, req gen.DeleteMetadataPinRequestObject) (gen.DeleteMetadataPinResponseObject, error) {
	backend, err := s.metadataCredentialBackend()
	if err != nil {
		return nil, err
	}
	return gen.DeleteMetadataPin204Response{}, backend.DeleteMetadataCredential(ctx, req.Source, MetadataPIN)
}

func (s *server) TestMetadataCredential(ctx context.Context, req gen.TestMetadataCredentialRequestObject) (gen.TestMetadataCredentialResponseObject, error) {
	backend, err := s.metadataCredentialBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.TestMetadataCredential(ctx, req.Source)
	return gen.TestMetadataCredential200JSONResponse(body), err
}

// secretValue reads a write-only request field; the contract requires it,
// so nil only reaches here from a non-validating caller.
func secretValue(secret *string) string {
	if secret == nil {
		return ""
	}
	return *secret
}
