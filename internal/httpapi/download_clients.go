package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

type torrentClientBackend interface {
	GetTorrentClient(context.Context) (gen.TorrentClient, error)
	ReplaceTorrentClient(context.Context, gen.TorrentClientInput) (gen.TorrentClient, error)
	DeleteTorrentClient(context.Context) error
	TestTorrentClient(context.Context) (gen.TorrentClientTest, error)
	ListUnmanagedDownloadItems(context.Context) (gen.UnmanagedDownloadItems, error)
}

func (s *server) torrentClientBackend() (torrentClientBackend, error) {
	backend, ok := s.backend.(torrentClientBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "Torrent client settings are unavailable."}
	}
	return backend, nil
}

func (s *server) GetTorrentClient(ctx context.Context, _ gen.GetTorrentClientRequestObject) (gen.GetTorrentClientResponseObject, error) {
	backend, err := s.torrentClientBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetTorrentClient(ctx)
	return gen.GetTorrentClient200JSONResponse(body), err
}

func (s *server) ReplaceTorrentClient(ctx context.Context, req gen.ReplaceTorrentClientRequestObject) (gen.ReplaceTorrentClientResponseObject, error) {
	backend, err := s.torrentClientBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceTorrentClient(ctx, *req.Body)
	return gen.ReplaceTorrentClient200JSONResponse(body), err
}

func (s *server) DeleteTorrentClient(ctx context.Context, _ gen.DeleteTorrentClientRequestObject) (gen.DeleteTorrentClientResponseObject, error) {
	backend, err := s.torrentClientBackend()
	if err != nil {
		return nil, err
	}
	return gen.DeleteTorrentClient204Response{}, backend.DeleteTorrentClient(ctx)
}

func (s *server) TestTorrentClient(ctx context.Context, _ gen.TestTorrentClientRequestObject) (gen.TestTorrentClientResponseObject, error) {
	backend, err := s.torrentClientBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.TestTorrentClient(ctx)
	return gen.TestTorrentClient200JSONResponse(body), err
}

func (s *server) ListUnmanagedDownloadItems(ctx context.Context, _ gen.ListUnmanagedDownloadItemsRequestObject) (gen.ListUnmanagedDownloadItemsResponseObject, error) {
	backend, err := s.torrentClientBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListUnmanagedDownloadItems(ctx)
	return gen.ListUnmanagedDownloadItems200JSONResponse(body), err
}
