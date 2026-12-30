package identity

import (
	"context"
	"net/http"
	"net/netip"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// Federation owns the OIDC, forward-auth and media-server verifier caches.
type Federation struct {
	store         *store.Store
	credentials   *Service
	auditTransact AuditTransaction
	metadata      func(context.Context) AuditMeta
	now           func() time.Time
	callContext   func(context.Context) (context.Context, context.CancelFunc)
	localHTTPURL  string
	serverID      func() string
	version       string
	oidc          oidcRegistry
	forward       forwardAuthState
	mediaServers  mediaServerRegistry
}

type FederationInputs struct {
	LocalHTTPURL   string
	ServerID       func() string
	Version        string
	BootstrapGroup string
	OIDCHTTPClient *http.Client
	PlexTVOrigin   string
	CallContext    func(context.Context) (context.Context, context.CancelFunc)
}

func NewFederation(credentials *Service, inputs FederationInputs) *Federation {
	return &Federation{
		store: credentials.store, credentials: credentials, auditTransact: credentials.auditTransact,
		metadata: credentials.metadata, now: credentials.Now, localHTTPURL: inputs.LocalHTTPURL,
		serverID: inputs.ServerID, version: inputs.Version, callContext: inputs.CallContext,
		oidc:         oidcRegistry{bootstrapGroup: inputs.BootstrapGroup, client: inputs.OIDCHTTPClient},
		mediaServers: mediaServerRegistry{plexOrigin: inputs.PlexTVOrigin},
	}
}

// OIDCOwnerBootstrap reports whether the configured provider owns setup.
func (app *Federation) OIDCOwnerBootstrap() bool { return app.oidc.bootstrapGroup != "" }

type OIDCCallback struct {
	Code, State, Error *string
}

// SecretChange preserves omission, clearing and replacement on provider edits.
type SecretChange struct {
	Specified bool
	Value     *string
}

// OIDCStart is the redirect that begins an OIDC sign-in.
type OIDCStart struct {
	URL     string
	Cookie  string
	Expires time.Time
}

// ForwardAuthPolicy is the deployment's trusted proxies (BONNYREAD_TRUSTED_PROXIES,
// DEP-061) and the Owner's forward-auth settings (IAM-045–IAM-047).
type ForwardAuthPolicy struct {
	TrustedProxies []netip.Prefix
	Enabled        bool
	UserHeader     string
	GroupsHeader   string
	EmailHeader    string
	NameHeader     string
}

// ForwardAuthAssertion is what a trusted proxy said about the user.
type ForwardAuthAssertion struct {
	User   string
	Groups []string
	Email  string
	Name   string
}

type OIDCSummary struct{ Slug, DisplayName string }

type MediaServerSummary struct{ ID, Name, Kind string }
