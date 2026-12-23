//go:build stagedrequests

package main

import (
	"net/http"

	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/requestapi"
)

// newAPI also serves the draft request, quota and TV discovery operations.
// Only the browser suite builds this variant (-tags stagedrequests); release
// images and the default build never include it.
func newAPI(core *app.App, publicOrigin string) (http.Handler, error) {
	return requestapi.New(core, publicOrigin)
}
