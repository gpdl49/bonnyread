//go:build !stagedrequests

package main

import (
	"net/http"

	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/httpapi"
)

// newAPI serves the published contract only. The draft request operations
// stay out of every default build (see api_staged.go).
func newAPI(core *app.App, publicOrigin string) (http.Handler, error) {
	return httpapi.New(core, publicOrigin)
}
