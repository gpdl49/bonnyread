package acquisition

import (
	"context"
	"net/url"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
)

// IndexerDriver is what search, RSS and grab need from an indexer
// (03-acquisition §2). Newznab/Torznab and Cardigann implement it.
type IndexerDriver interface {
	Capabilities(context.Context) (Caps, error)
	Query(context.Context, url.Values, int, int) (Page, error)
	FetchTorrent(context.Context, string) ([]byte, error)
	FetchNZB(context.Context, string) ([]byte, error)
	CloseIdleConnections()
}

var _ IndexerDriver = (*IndexerClient)(nil)

type EgressDriverFactory func(*httpx.Proxy, *httpx.Solver, func(context.Context) error) (IndexerDriver, error)

func BuildOutboundIndexer(row *ent.Indexer, proxy *httpx.Proxy, solver *httpx.Solver, beforeReplay func(context.Context) error, factories map[indexer.Driver]EgressDriverFactory) (IndexerDriver, error) {
	if factory := factories[row.Driver]; factory != nil {
		return factory(proxy, solver, beforeReplay)
	}
	switch row.Driver {
	case indexer.DriverNewznab, indexer.DriverTorznab:
		return NewIndexerWithEgress(row.BaseURL, row.APIKey, proxy, solver, beforeReplay)
	default:
		return nil, &RequestError{Class: "definition"}
	}
}
