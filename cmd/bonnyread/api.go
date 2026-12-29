package main

import (
	"net/http"

	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"
	"github.com/gpdl49/bonnyread/internal/app"
)

// newAPI serves the published contract (api/openapi.yaml): the first-live
// operations and the TV season and series request operations, with request
// events in the notification catalogs.
func newAPI(core *app.App, publicOrigin string) (http.Handler, error) {
	return requestapi.New(core, publicOrigin,
		core.RequestAPI(),
		core, // Quotas
		core, // Policies
		core, // Discovery
		core, // Issues
		core, // Staged notifications
	)
}
