package store

import (
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// newCatalog opens an ent client with the catalog's invariant hooks.
func newCatalog(options ...ent.Option) *ent.Client {
	client := ent.NewClient(options...)
	client.Download.Use(downloadrow.PhaseHook)
	return client
}
