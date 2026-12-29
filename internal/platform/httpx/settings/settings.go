// Package settings connects outbound HTTP policy to the application catalog.
package settings

import (
	"context"
	"fmt"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/egressproxy"
)

func Proxy(ctx context.Context, catalog *ent.Client, id *string) (*httpx.Proxy, string, error) {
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
	return &httpx.Proxy{
		Kind: string(proxy.Kind), URL: proxy.URL, Username: proxy.Username, Password: proxy.Password,
	}, fmt.Sprintf("%s:%d", proxy.ID, proxy.Version), nil
}

func Solver(row *ent.Solver) httpx.SolverConfig {
	return httpx.SolverConfig{
		ID: row.ID, URL: row.URL, MaxSessions: row.MaxSessions, Timeout: time.Duration(row.TimeoutSeconds) * time.Second,
	}
}
