package httpapi

import (
	"context"
	"io"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// PluginBackend manages installed plug-ins and trust keys (PLT-144 to
// PLT-146, PLT-152).
type PluginBackend interface {
	ListPlugins(context.Context) (gen.PluginList, error)
	InstallPlugin(ctx context.Context, body io.Reader, length int64, allowUnsigned bool) (gen.PluginInstallResult, error)
	GetPlugin(context.Context, string) (gen.PluginVersion, error)
	DeletePlugin(context.Context, string) error
	ApprovePlugin(context.Context, string, gen.PluginApproval) (gen.PluginVersion, error)
	SetPluginEnabled(context.Context, string, bool) (gen.PluginVersion, error)
	ListPluginTrustKeys(context.Context) ([]gen.PluginTrustKey, error)
	AddPluginTrustKey(context.Context, gen.PluginTrustKeyCreate) (gen.PluginTrustKey, error)
	DeletePluginTrustKey(context.Context, string) error
}

func (s *server) pluginBackend() (PluginBackend, error) {
	backend, ok := s.backend.(PluginBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage plug-ins."}
	}
	return backend, nil
}

func (s *server) ListPlugins(ctx context.Context, _ gen.ListPluginsRequestObject) (gen.ListPluginsResponseObject, error) {
	backend, err := s.pluginBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListPlugins(ctx)
	return gen.ListPlugins200JSONResponse(body), err
}

func (s *server) InstallPlugin(ctx context.Context, req gen.InstallPluginRequestObject) (gen.InstallPluginResponseObject, error) {
	backend, err := s.pluginBackend()
	if err != nil {
		return nil, err
	}
	length, _ := ctx.Value(streamLengthKey{}).(int64)
	body, err := backend.InstallPlugin(ctx, req.Body, length, req.Params.AllowUnsigned != nil && *req.Params.AllowUnsigned)
	return gen.InstallPlugin201JSONResponse(body), err
}

func (s *server) GetPlugin(ctx context.Context, req gen.GetPluginRequestObject) (gen.GetPluginResponseObject, error) {
	backend, err := s.pluginBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetPlugin(ctx, req.PluginVersionId.String())
	return gen.GetPlugin200JSONResponse(body), err
}

func (s *server) DeletePlugin(ctx context.Context, req gen.DeletePluginRequestObject) (gen.DeletePluginResponseObject, error) {
	backend, err := s.pluginBackend()
	if err != nil {
		return nil, err
	}
	return gen.DeletePlugin204Response{}, backend.DeletePlugin(ctx, req.PluginVersionId.String())
}

func (s *server) ApprovePlugin(ctx context.Context, req gen.ApprovePluginRequestObject) (gen.ApprovePluginResponseObject, error) {
	backend, err := s.pluginBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ApprovePlugin(ctx, req.PluginVersionId.String(), *req.Body)
	return gen.ApprovePlugin200JSONResponse(body), err
}

func (s *server) EnablePlugin(ctx context.Context, req gen.EnablePluginRequestObject) (gen.EnablePluginResponseObject, error) {
	backend, err := s.pluginBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.SetPluginEnabled(ctx, req.PluginVersionId.String(), true)
	return gen.EnablePlugin200JSONResponse(body), err
}

func (s *server) DisablePlugin(ctx context.Context, req gen.DisablePluginRequestObject) (gen.DisablePluginResponseObject, error) {
	backend, err := s.pluginBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.SetPluginEnabled(ctx, req.PluginVersionId.String(), false)
	return gen.DisablePlugin200JSONResponse(body), err
}

func (s *server) ListPluginTrustKeys(ctx context.Context, _ gen.ListPluginTrustKeysRequestObject) (gen.ListPluginTrustKeysResponseObject, error) {
	backend, err := s.pluginBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListPluginTrustKeys(ctx)
	return gen.ListPluginTrustKeys200JSONResponse(body), err
}

func (s *server) AddPluginTrustKey(ctx context.Context, req gen.AddPluginTrustKeyRequestObject) (gen.AddPluginTrustKeyResponseObject, error) {
	backend, err := s.pluginBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.AddPluginTrustKey(ctx, *req.Body)
	return gen.AddPluginTrustKey201JSONResponse(body), err
}

func (s *server) DeletePluginTrustKey(ctx context.Context, req gen.DeletePluginTrustKeyRequestObject) (gen.DeletePluginTrustKeyResponseObject, error) {
	backend, err := s.pluginBackend()
	if err != nil {
		return nil, err
	}
	return gen.DeletePluginTrustKey204Response{}, backend.DeletePluginTrustKey(ctx, req.TrustKeyId.String())
}
