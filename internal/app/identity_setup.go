package app

import (
	"net"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
)

// loopbackOnly reports whether the HTTP listener binds a loopback address and
// the public origin is a loopback host (IAM-024 "loopback-only"). A loopback
// listener behind a reverse proxy with a non-loopback origin is not
// loopback-only. Empty values mean the default 127.0.0.1 listener and origin.
func loopbackOnly(listen, origin string) bool {
	if listen != "" {
		host, _, err := net.SplitHostPort(listen)
		if err != nil || !loopbackHost(host) {
			return false
		}
	}
	if origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !loopbackHost(u.Hostname()) {
			return false
		}
	}
	return true
}

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

func (app *App) setupIdentity(config Config) error {
	// A trusted reverse proxy makes the server reachable from elsewhere.
	app.loopbackOnly = loopbackOnly(config.ListenAddress, config.PublicOrigin) && len(config.TrustedProxies) == 0
	app.localHTTPURL = config.PublicOrigin
	if app.localHTTPURL == "" {
		app.localHTTPURL = "http://127.0.0.1:7979"
	}
	app.localHTTPURL = strings.TrimRight(app.localHTTPURL, "/") + config.MountPath
	app.now = time.Now
	app.setupURLs.log, app.setupURLs.out = config.SetupURLLog, os.Stdout
	var err error
	app.auditRetentionDays, err = identity.AuditRetention(config.AuditRetentionDays)
	if err != nil {
		return err
	}
	app.credentials = identity.NewService(app.store, app.auditTransact, identity.ServiceInputs{
		Metadata: httpapi.AuditMetadata, Now: app.clock, LoopbackOnly: app.serverLoopbackOnly,
		CloseSessions: httpapi.CloseSessionStreams, UseTOTP: useTOTP, UseRecoveryCode: useRecoveryCode,
		BreachedURL: func() string { return app.breachedOnlineURL },
	})
	app.federation = identity.NewFederation(app.credentials, identity.FederationInputs{
		LocalHTTPURL: app.localHTTPURL, ServerID: app.ServerID, Version: BuildVersion,
		BootstrapGroup: config.BootstrapOwnerOIDCGroup, OIDCHTTPClient: config.OIDCHTTPClient,
		PlexTVOrigin: config.PlexTVOrigin, CallContext: callContext,
	})
	return nil
}

func (app *App) clock() time.Time {
	if app.now != nil {
		return app.now()
	}
	return time.Now()
}
