// Package mediaserver verifies media-server sign-ins
// (10-identity-and-access.md §Media-server sign-in, IAM-040–IAM-043).
//
// Plex: the browser runs the plex.tv PIN flow and hands the core a Plex
// token. The core asks plex.tv who the token belongs to and whether that
// account can reach the configured server, matched by its clientIdentifier:
// as its owner, a Plex Home user or a user it is shared with (IAM-041).
//
// Jellyfin and Emby: the core posts the username and password to the
// server's AuthenticateByName endpoint. A successful sign-in proves the
// account can use this server; the server's access token is then ended.
//
// Tokens are never returned to callers that do not need them and are not
// stored (IAM-042). TLS verification is always on (IAM-004); a server may
// add a custom CA bundle. Redirects are not followed, so a credential is
// never replayed to another origin.
package mediaserver

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

// Kind is the media-server product.
type Kind string

const (
	Plex     Kind = "plex"
	Jellyfin Kind = "jellyfin"
	Emby     Kind = "emby"
)

// PlexTVOrigin is plex.tv's production origin.
const PlexTVOrigin = "https://plex.tv"

// Product names bonnyread to plex.tv, Jellyfin and Emby.
const Product = "Bonnyread"

const (
	maxBody        = 1 << 20
	requestTimeout = 15 * time.Second
)

var (
	// ErrInvalidCredentials reports a token, username or password the
	// server refused.
	ErrInvalidCredentials = errors.New("mediaserver: invalid credentials")
	// ErrNoAccess reports a valid account that cannot use this server. The
	// Account returned with it identifies the account.
	ErrNoAccess = errors.New("mediaserver: no access to this server")
	// ErrUnavailable reports a server or plex.tv that could not be reached
	// or answered unexpectedly.
	ErrUnavailable = errors.New("mediaserver: server unavailable")
)

// Access is how an account reaches the server.
type Access string

const (
	AccessOwner  Access = "owner"  // Plex: the server's owner
	AccessHome   Access = "home"   // Plex: a Plex Home user of the owner
	AccessShared Access = "shared" // Plex: a user the server is shared with
	AccessUser   Access = "user"   // Jellyfin, Emby: a user of the server
	AccessAdmin  Access = "admin"  // Jellyfin, Emby: an administrator
)

// Account is a verified media-server account. ServerID namespaces the
// account id on Jellyfin and Emby; it is empty for Plex, whose account ids
// are global.
type Account struct {
	ID       string
	Username string
	Email    string
	ServerID string
	Access   Access
}

// Config is one configured server.
type Config struct {
	Kind Kind
	// URL is the server's base URL. Jellyfin and Emby are contacted there;
	// for Plex it is used only to read the machine identifier.
	URL string
	// MachineIdentifier is the Plex server's clientIdentifier.
	MachineIdentifier string
	// CACertificates is an optional PEM bundle that replaces the system
	// roots for the server (IAM-004). plex.tv always uses system roots.
	CACertificates string
	Proxy          *httpx.Proxy
	// ClientIdentifier names this bonnyread installation to the server.
	ClientIdentifier string
	// Version is the bonnyread version sent to the server.
	Version string
	// PlexTVOrigin replaces https://plex.tv. Test-only.
	PlexTVOrigin string
}

type httpClient interface {
	Do(*http.Request) (*http.Response, error)
	CloseIdleConnections()
}

// Client verifies sign-ins against one server. It is safe for concurrent use.
type Client struct {
	config Config
	server httpClient
	plex   httpClient
}

// ValidateURL checks a server base URL: http or https with a host, and no
// credentials, query or fragment.
func ValidateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Hostname() == "" {
		return errors.New("the URL must be an http or https URL")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") {
		return errors.New("the URL may not contain credentials, a query or a fragment")
	}
	return nil
}

func newHTTPClient(origin, caCertificates string, proxy *httpx.Proxy) (*httpx.Client, error) {
	target, err := url.Parse(origin)
	if err != nil {
		return nil, errors.New("invalid media server origin")
	}
	var roots *x509.CertPool
	if caCertificates != "" {
		roots = x509.NewCertPool()
		if !roots.AppendCertsFromPEM([]byte(caCertificates)) {
			return nil, errors.New("the CA bundle contains no PEM certificates")
		}
	}
	return httpx.New(httpx.Policy{
		Purpose: "media-server", Class: httpx.AdminConfigured, Host: target.Hostname(),
		Proxy: proxy, EnvironmentProxy: proxy == nil, RootCAs: roots,
		Timeout: requestTimeout, MaxResponseBytes: maxBody, DisableRetries: true, UserAgent: "Go-http-client/1.1",
		DialTimeout: 30 * time.Second, TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 90 * time.Second,
	})
}

// New returns a client for config.
func New(config Config) (*Client, error) {
	switch config.Kind {
	case Plex, Jellyfin, Emby:
	default:
		return nil, fmt.Errorf("unknown media server kind %q", config.Kind)
	}
	if err := ValidateURL(config.URL); err != nil {
		return nil, err
	}
	config.URL = strings.TrimRight(config.URL, "/")
	if config.PlexTVOrigin == "" {
		config.PlexTVOrigin = PlexTVOrigin
	}
	config.PlexTVOrigin = strings.TrimRight(config.PlexTVOrigin, "/")
	if config.ClientIdentifier == "" {
		config.ClientIdentifier = "bonnyread"
	}
	if config.Version == "" {
		config.Version = "dev"
	}
	server, err := newHTTPClient(config.URL, config.CACertificates, config.Proxy)
	if err != nil {
		return nil, err
	}
	plex, err := newHTTPClient(config.PlexTVOrigin, "", config.Proxy)
	if err != nil {
		return nil, err
	}
	return &Client{config: config, server: server, plex: plex}, nil
}

// WithHTTPClient replaces both HTTP clients (tests with a TLS fixture).
func (c *Client) WithHTTPClient(client *http.Client) *Client {
	c.server, c.plex = client, client
	return c
}

// CloseIdleConnections releases pooled connections.
func (c *Client) CloseIdleConnections() {
	c.server.CloseIdleConnections()
	c.plex.CloseIdleConnections()
}

func (c *Client) plexHeaders(req *http.Request, token string) {
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Product", Product)
	req.Header.Set("X-Plex-Version", c.config.Version)
	req.Header.Set("X-Plex-Client-Identifier", c.config.ClientIdentifier)
	if token != "" {
		req.Header.Set("X-Plex-Token", token)
	}
}

// do sends req and decodes a JSON body into out. A 401 or 403 is
// ErrInvalidCredentials; other failures are ErrUnavailable.
func do(client httpClient, req *http.Request, out any) error {
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %s request failed", ErrUnavailable, req.Method)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
		return ErrInvalidCredentials
	case resp.StatusCode == http.StatusNoContent && out == nil:
		return nil
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
		return fmt.Errorf("%w: %s returned HTTP %d", ErrUnavailable, req.Method, resp.StatusCode)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(out); err != nil {
		return fmt.Errorf("%w: %s returned invalid JSON", ErrUnavailable, req.Method)
	}
	return nil
}

type plexUser struct {
	ID       json.Number `json:"id"`
	UUID     string      `json:"uuid"`
	Username string      `json:"username"`
	Title    string      `json:"title"`
	Email    string      `json:"email"`
}

type plexResource struct {
	ClientIdentifier string `json:"clientIdentifier"`
	Provides         string `json:"provides"`
	Owned            bool   `json:"owned"`
	Home             bool   `json:"home"`
}

// VerifyPlex validates a Plex token with plex.tv and checks that its
// account can reach the configured server (IAM-041). It returns the account
// with ErrNoAccess when the token is valid but the server is not among the
// account's resources. The token is used only for these two requests.
func (c *Client) VerifyPlex(ctx context.Context, token string) (Account, error) {
	if c.config.Kind != Plex {
		return Account{}, errors.New("not a Plex server")
	}
	if c.config.MachineIdentifier == "" {
		return Account{}, fmt.Errorf("%w: the Plex machine identifier is not configured", ErrUnavailable)
	}
	if token == "" || len(token) > 512 || strings.ContainsAny(token, "\r\n") {
		return Account{}, ErrInvalidCredentials
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.config.PlexTVOrigin+"/api/v2/user", nil)
	if err != nil {
		return Account{}, fmt.Errorf("%w: invalid Plex request", ErrUnavailable)
	}
	c.plexHeaders(req, token)
	var who plexUser
	if err := do(c.plex, req, &who); err != nil {
		return Account{}, err
	}
	id := who.ID.String()
	if _, err := strconv.ParseInt(id, 10, 64); err != nil || id == "0" {
		return Account{}, fmt.Errorf("%w: plex.tv returned no account id", ErrUnavailable)
	}
	account := Account{ID: id, Username: who.Username, Email: who.Email}
	if account.Username == "" {
		account.Username = who.Title
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, c.config.PlexTVOrigin+"/api/v2/resources?includeHttps=1", nil)
	if err != nil {
		return Account{}, fmt.Errorf("%w: invalid Plex request", ErrUnavailable)
	}
	c.plexHeaders(req, token)
	var resources []plexResource
	if err := do(c.plex, req, &resources); err != nil {
		if errors.Is(err, ErrInvalidCredentials) {
			// The token worked a moment ago: treat a refusal here as an outage.
			return Account{}, fmt.Errorf("%w: plex.tv refused the resource list", ErrUnavailable)
		}
		return Account{}, err
	}
	for _, resource := range resources {
		if resource.ClientIdentifier != c.config.MachineIdentifier || !provides(resource.Provides, "server") {
			continue
		}
		switch {
		case resource.Owned:
			account.Access = AccessOwner
		case resource.Home:
			account.Access = AccessHome
		default:
			account.Access = AccessShared
		}
		return account, nil
	}
	return account, ErrNoAccess
}

func provides(list, want string) bool {
	for item := range strings.SplitSeq(list, ",") {
		if strings.TrimSpace(item) == want {
			return true
		}
	}
	return false
}

// PlexMachineIdentifier reads the Plex server's machine identifier from its
// unauthenticated /identity endpoint.
func (c *Client) PlexMachineIdentifier(ctx context.Context) (string, error) {
	if c.config.Kind != Plex {
		return "", errors.New("not a Plex server")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.config.URL+"/identity", nil)
	if err != nil {
		return "", fmt.Errorf("%w: invalid Plex server request", ErrUnavailable)
	}
	c.plexHeaders(req, "")
	var body struct {
		MediaContainer struct {
			MachineIdentifier string `json:"machineIdentifier"`
		} `json:"MediaContainer"`
	}
	if err := do(c.server, req, &body); err != nil {
		return "", err
	}
	if body.MediaContainer.MachineIdentifier == "" {
		return "", fmt.Errorf("%w: the server did not report a machine identifier", ErrUnavailable)
	}
	return body.MediaContainer.MachineIdentifier, nil
}

// authorization is the X-Emby-Authorization header value that Jellyfin and
// Emby require to identify the client, with the access token when present.
func (c *Client) authorization(token string) string {
	quote := func(value string) string { return strings.NewReplacer(`"`, "", "\r", "", "\n", "").Replace(value) }
	value := fmt.Sprintf(`MediaBrowser Client="%s", Device="%s", DeviceId="%s", Version="%s"`,
		Product, Product, quote(c.config.ClientIdentifier), quote(c.config.Version))
	if token != "" {
		value += fmt.Sprintf(`, Token="%s"`, quote(token))
	}
	return value
}

type authenticateResult struct {
	User struct {
		ID       string `json:"Id"`
		Name     string `json:"Name"`
		ServerID string `json:"ServerId"`
		Policy   struct {
			IsAdministrator bool `json:"IsAdministrator"`
			IsDisabled      bool `json:"IsDisabled"`
		} `json:"Policy"`
	} `json:"User"`
	AccessToken string `json:"AccessToken"`
	ServerID    string `json:"ServerId"`
}

// AuthenticateByName signs in to a Jellyfin or Emby server with a username
// and password (IAM-041). On success the server's access token is ended
// right away (IAM-042); only the account is returned.
func (c *Client) AuthenticateByName(ctx context.Context, username, password string) (Account, error) {
	if c.config.Kind != Jellyfin && c.config.Kind != Emby {
		return Account{}, errors.New("not a Jellyfin or Emby server")
	}
	if username == "" {
		return Account{}, ErrInvalidCredentials
	}
	payload, err := json.Marshal(map[string]string{"Username": username, "Pw": password})
	if err != nil {
		return Account{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.config.URL+"/Users/AuthenticateByName", bytes.NewReader(payload))
	if err != nil {
		return Account{}, fmt.Errorf("%w: invalid sign-in request", ErrUnavailable)
	}
	req.GetBody = nil
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Emby-Authorization", c.authorization(""))
	var result authenticateResult
	if err := do(c.server, req, &result); err != nil {
		return Account{}, err
	}
	if result.AccessToken != "" {
		c.endSession(ctx, result.AccessToken)
	}
	serverID := result.ServerID
	if serverID == "" {
		serverID = result.User.ServerID
	}
	if result.User.ID == "" || serverID == "" || len(result.User.ID) > 256 || len(serverID) > 256 {
		return Account{}, fmt.Errorf("%w: the server returned no user or server id", ErrUnavailable)
	}
	account := Account{ID: result.User.ID, Username: result.User.Name, ServerID: serverID, Access: AccessUser}
	if result.User.Policy.IsAdministrator {
		account.Access = AccessAdmin
	}
	if result.User.Policy.IsDisabled {
		return account, ErrNoAccess
	}
	return account, nil
}

// endSession ends the access token AuthenticateByName created, so no device
// session of bonnyread lingers on the server. Failure is ignored: the token
// is discarded either way.
func (c *Client) endSession(ctx context.Context, token string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.config.URL+"/Sessions/Logout", nil)
	if err != nil {
		return
	}
	req.Header.Set("X-Emby-Authorization", c.authorization(token))
	req.Header.Set("X-Emby-Token", token)
	_ = do(c.server, req, nil)
}
