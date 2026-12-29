package app

import (
	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/notify"
	"github.com/gpdl49/bonnyread/internal/nzbfast"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/plugins"
	"github.com/gpdl49/bonnyread/internal/store"
)

// Provider constructors used directly by the composition root. Dynamic
// connections remain in their existing owners and use their current settings.
type providerFactories struct {
	indexer       func(string, string) (*acquisition.Client, error)
	nzbfast       func(string, string) (*nzbfast.Client, error)
	tvdb          func(tvdb.Config) (*tvdb.Client, error)
	tmdb          func(tmdb.Config) (*tmdb.Client, error)
	notifications func(*store.Store, notify.Options) *notify.Service
	pluginHost    func(string) (*plugins.Host, error)
}

func builtInProviderFactories() providerFactories {
	return providerFactories{
		indexer: acquisition.New, nzbfast: nzbfast.New, tvdb: tvdb.New, tmdb: tmdb.New,
		notifications: notify.New, pluginHost: plugins.NewHost,
	}
}

func (p providerFactories) register(r *registry.Registrar) error {
	for _, entry := range []struct {
		category, name string
		factory        any
	}{
		{"indexer", "legacy", p.indexer},
		{"download client", "nzbfast", p.nzbfast},
		{"metadata", string(tvdb.SourceID), p.tvdb},
		{"metadata", string(tmdb.SourceID), p.tmdb},
		{"notification", "built-in service", p.notifications},
		{"plugin", "wasm", p.pluginHost},
	} {
		if err := r.Provider(entry.category, entry.name, entry.factory); err != nil {
			return err
		}
	}
	return nil
}
