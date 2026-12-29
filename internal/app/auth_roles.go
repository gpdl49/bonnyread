package app

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// roleGrants is the built-in permission matrix of IAM-071. Each role
// assignment applies its role's grants within the assignment's scope
// (IAM-063, auth_scopes.go); own/any ownership is a property of the
// assignment, not of individual grants.
var roleGrants = map[user.Role][]string{
	user.RoleOwner: {"*"},
	user.RoleAdmin: {
		"library:*", "discover:read", "request:*", "issue:*", "activity:*",
		"indexer:*", "download_client:*", "media_management:*", "import_list:*", "subtitle:*", "notification:*", "media_server:*",
		"profile:*", "user:*", "role:read", "auth_settings:read", "credential:*", "system:*", "metrics:read", "audit:read",
		"settings:read", "settings:manage",
	},
	user.RoleManager: {
		"library:*", "discover:read", "request:*", "issue:*", "activity:*",
		"indexer:read", "download_client:read", "media_management:read", "import_list:read", "subtitle:read", "notification:read", "media_server:read",
		"profile:*", "system:read:health", "system:read:jobs",
	},
	user.RoleMember: {
		"library:read", "library:execute:search", "discover:read", "request:create", "request:read", "request:update",
		"issue:create", "issue:read", "activity:read", "system:read:health",
	},
	user.RoleRequester: {"discover:read", "request:create", "request:read", "request:update", "issue:create", "issue:read"},
	user.RoleViewer:    {"library:read", "discover:read", "request:read", "issue:read", "activity:read"},
	user.RoleService:   {},
}

// apiKeyPresets are the service-account presets of IAM-074.
var apiKeyPresets = map[gen.ApiKeyPreset][]string{
	gen.Metrics:    {"metrics:read"},
	gen.Automation: {"library:read", "library:execute", "activity:read", "request:create"},
}

// permissionResources is the IAM-062 vocabulary plus `settings`, which the
// settings preview operation declares.
var permissionResources = map[string]bool{
	"library": true, "request": true, "issue": true, "discover": true, "activity": true, "indexer": true,
	"download_client": true, "profile": true, "media_management": true, "import_list": true, "subtitle": true,
	"notification": true, "media_server": true, "user": true, "role": true, "credential": true, "auth_settings": true,
	"system": true, "metrics": true, "audit": true, "settings": true,
}

var permissionActions = map[string]bool{
	"read": true, "create": true, "update": true, "delete": true, "execute": true, "approve": true, "manage": true, "*": true,
}

// permissionFacets lists the facets of IAM-061.
var permissionFacets = map[string]map[string]bool{
	"library:execute": {"search": true, "grab": true, "import": true, "rename": true},
	"system:read":     {"health": true, "jobs": true, "logs": true},
	"activity:update": {"processing": true},
}

// validPermission reports whether perm is in the resource × action × facet
// vocabulary (IAM-061, IAM-062, API-032).
func validPermission(perm string) bool {
	parts := strings.Split(perm, ":")
	if len(parts) < 2 || len(parts) > 3 || !permissionResources[parts[0]] || !permissionActions[parts[1]] {
		return false
	}
	return len(parts) == 2 || permissionFacets[parts[0]+":"+parts[1]][parts[2]]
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
	app.auditRetentionDays = config.AuditRetentionDays
	if app.auditRetentionDays == 0 {
		app.auditRetentionDays = defaultAuditRetentionDays
	}
	if app.auditRetentionDays < minAuditRetentionDays {
		return fmt.Errorf("audit retention must be at least %d days", minAuditRetentionDays)
	}
	return nil
}
