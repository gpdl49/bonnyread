package httpapi

import (
	"context"
	"net/http"
	"strings"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// IrcBackend manages IRC networks and announce injection (03-acquisition
// §14).
type IrcBackend interface {
	ListIrcDefinitions(context.Context) (gen.IrcDefinitionList, error)
	ListIrcNetworks(context.Context) (gen.IrcNetworkList, error)
	GetIrcNetwork(context.Context, string) (gen.IrcNetwork, string, error)
	CreateIrcNetwork(context.Context, gen.IrcNetworkCreate) (gen.IrcNetwork, string, error)
	UpdateIrcNetwork(context.Context, string, string, gen.IrcNetworkUpdate) (gen.IrcNetwork, string, error)
	DeleteIrcNetwork(context.Context, string, string) error
	InjectIndexerAnnounce(context.Context, string, gen.IrcAnnounceInject) (gen.IrcAnnounceResult, error)
}

func (s *server) ircBackend() (IrcBackend, error) {
	backend, ok := s.backend.(IrcBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage IRC networks."}
	}
	return backend, nil
}

func (s *server) ListIrcDefinitions(ctx context.Context, _ gen.ListIrcDefinitionsRequestObject) (gen.ListIrcDefinitionsResponseObject, error) {
	backend, err := s.ircBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListIrcDefinitions(ctx)
	return gen.ListIrcDefinitions200JSONResponse(body), err
}

func (s *server) ListIrcNetworks(ctx context.Context, _ gen.ListIrcNetworksRequestObject) (gen.ListIrcNetworksResponseObject, error) {
	backend, err := s.ircBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListIrcNetworks(ctx)
	return gen.ListIrcNetworks200JSONResponse(body), err
}

func (s *server) GetIrcNetwork(ctx context.Context, req gen.GetIrcNetworkRequestObject) (gen.GetIrcNetworkResponseObject, error) {
	backend, err := s.ircBackend()
	if err != nil {
		return nil, err
	}
	body, tag, err := backend.GetIrcNetwork(ctx, req.NetworkId.String())
	return gen.GetIrcNetwork200JSONResponse{Body: body, Headers: gen.GetIrcNetwork200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) CreateIrcNetwork(ctx context.Context, req gen.CreateIrcNetworkRequestObject) (gen.CreateIrcNetworkResponseObject, error) {
	backend, err := s.ircBackend()
	if err != nil {
		return nil, err
	}
	body, tag, err := backend.CreateIrcNetwork(ctx, *req.Body)
	return gen.CreateIrcNetwork201JSONResponse{Body: body, Headers: gen.CreateIrcNetwork201ResponseHeaders{ETag: &tag}}, err
}

func (s *server) UpdateIrcNetwork(ctx context.Context, req gen.UpdateIrcNetworkRequestObject) (gen.UpdateIrcNetworkResponseObject, error) {
	backend, err := s.ircBackend()
	if err != nil {
		return nil, err
	}
	body, tag, err := backend.UpdateIrcNetwork(ctx, req.NetworkId.String(), strings.TrimSpace(deref(req.Params.IfMatch)), *req.Body)
	return gen.UpdateIrcNetwork200JSONResponse{Body: body, Headers: gen.UpdateIrcNetwork200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) DeleteIrcNetwork(ctx context.Context, req gen.DeleteIrcNetworkRequestObject) (gen.DeleteIrcNetworkResponseObject, error) {
	backend, err := s.ircBackend()
	if err != nil {
		return nil, err
	}
	err = backend.DeleteIrcNetwork(ctx, req.NetworkId.String(), deref(req.Params.IfMatch))
	return gen.DeleteIrcNetwork204Response{}, err
}

func (s *server) InjectIndexerAnnounce(ctx context.Context, req gen.InjectIndexerAnnounceRequestObject) (gen.InjectIndexerAnnounceResponseObject, error) {
	backend, err := s.ircBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.InjectIndexerAnnounce(ctx, req.IndexerId.String(), *req.Body)
	return gen.InjectIndexerAnnounce200JSONResponse(body), err
}
