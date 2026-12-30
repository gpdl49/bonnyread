// Package settings connects outbound HTTP policy to the application catalog.
package settings

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/egressproxy"
)

// RequestKind identifies one consumer of the default proxy. Its zero value is invalid.
type RequestKind struct{ name string }

func Trackers() RequestKind        { return RequestKind{"trackers"} }
func DownloadClients() RequestKind { return RequestKind{"download_clients"} }
func Metadata() RequestKind        { return RequestKind{"metadata"} }
func SignIn() RequestKind          { return RequestKind{"sign_in"} }
func Notifications() RequestKind   { return RequestKind{"notifications"} }
func Feeds() RequestKind           { return RequestKind{"feeds"} }

func Proxy(ctx context.Context, catalog *ent.Client, kind RequestKind, id *string) (*httpx.Proxy, string, error) {
	if kind == (RequestKind{}) {
		return nil, "", fmt.Errorf("outbound request kind is required")
	}
	var proxy *ent.EgressProxy
	var err error
	if id == nil {
		proxy, err = catalog.EgressProxy.Query().Where(egressproxy.IsDefaultEQ(true)).Only(ctx)
		if ent.IsNotFound(err) {
			return nil, "direct", nil
		}
	} else {
		proxy, err = catalog.EgressProxy.Get(ctx, *id)
	}
	if err != nil {
		return nil, "", err
	}
	if id == nil && !slices.Contains(proxy.DefaultKinds, kind.name) {
		return nil, "direct", nil
	}
	return &httpx.Proxy{
		Kind: string(proxy.Kind), URL: proxy.URL, Username: proxy.Username, Password: proxy.Password,
	}, fmt.Sprintf("%s:%d", proxy.ID, proxy.Version), nil
}

// DefaultProxy resolves a kind's current default route for long-lived clients.
func DefaultProxy(catalog *ent.Client, kind RequestKind) httpx.ProxyResolver {
	return func(ctx context.Context) (*httpx.Proxy, string, error) {
		return Proxy(ctx, catalog, kind, nil)
	}
}

func Solver(row *ent.Solver) httpx.SolverConfig {
	return httpx.SolverConfig{
		ID: row.ID, URL: row.URL, MaxSessions: row.MaxSessions, Timeout: time.Duration(row.TimeoutSeconds) * time.Second,
	}
}
