package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/platform/lan"
)

// AttachLAN connects the main listener before the server starts serving.
func (app *App) AttachLAN(controller identity.LANController) { app.lan = controller }

// serverLoopbackOnly applies IAM-024: the configured listener is loopback
// only and "Allow access from other devices" is off.
func (app *App) serverLoopbackOnly() bool {
	return app.loopbackOnly && (app.lan == nil || !app.lan.Status().Enabled)
}

// reachableURLs are the server's URLs, loopback first, and the certificate
// fingerprint while TLS mode is self-signed (API-089, API-099).
func (app *App) reachableURLs() ([]string, string) {
	if app.lan == nil {
		return []string{app.localHTTPURL}, ""
	}
	status := app.lan.Status()
	return status.URLs, status.Fingerprint
}

// LANToggleable reports whether the deployment leaves the listener to the
// "Allow access from other devices" switch: a loopback listener and public
// origin, no trusted proxy (as for IAM-024) and no explicit TLS mode.
func (app *App) LANToggleable(tlsMode string) bool {
	return app.loopbackOnly && (tlsMode == "" || tlsMode == lan.TLSOff)
}

// ServerID is the instance ID served as `/meta.serverId`.
func (app *App) ServerID() string { return app.server.InstanceID }
