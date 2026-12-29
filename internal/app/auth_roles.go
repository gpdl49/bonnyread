package app

import (
	"net"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

// apiKeyPresets are the service-account presets of IAM-074.
var apiKeyPresets = map[gen.ApiKeyPreset][]string{
	gen.Metrics:    {"metrics:read"},
	gen.Automation: {"library:read", "library:execute", "activity:read", "request:create"},
}

// foldUsername compares usernames after NFKC case folding (IAM-013).
func foldUsername(name string) string {
	return norm.NFKC.String(cases.Fold().String(norm.NFKC.String(name)))
}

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
	app.oidc.bootstrapGroup, app.oidc.client = config.BootstrapOwnerOIDCGroup, config.OIDCHTTPClient
	app.mediaServers.plexOrigin = config.PlexTVOrigin
	var err error
	app.auditRetentionDays, err = identity.AuditRetention(config.AuditRetentionDays)
	return err
}
