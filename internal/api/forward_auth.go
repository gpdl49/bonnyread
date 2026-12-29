package api

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

// CredentialForwardAuth is a request authenticated per request by trusted
// reverse-proxy headers (IAM-049). Nothing is stored.
const CredentialForwardAuth access.CredentialKind = "forward_auth"

// ForwardAuthPolicy is the deployment's trusted proxies (TRUSTED_PROXIES,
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

// ForwardAuthBackend serves trusted proxies and forward-auth sign-in. A
// backend without it trusts no proxy and has no forward-auth.
type ForwardAuthBackend interface {
	// ForwardAuthPolicy is read on every request and must be cheap.
	ForwardAuthPolicy() ForwardAuthPolicy
	// AuthenticateForwardAuth resolves the asserted user. A refused
	// assertion returns an unauthenticated Principal and no error.
	AuthenticateForwardAuth(ctx context.Context, assertion ForwardAuthAssertion) (access.Principal, error)
	GetForwardAuthSettings(ctx context.Context) (gen.ForwardAuthSettings, error)
	ReplaceForwardAuthSettings(ctx context.Context, input gen.ForwardAuthSettingsInput) (gen.ForwardAuthSettings, error)
}

func (s *server) forwardAuth() (ForwardAuthBackend, ForwardAuthPolicy) {
	backend, ok := s.backend.(ForwardAuthBackend)
	if !ok {
		return nil, ForwardAuthPolicy{}
	}
	return backend, backend.ForwardAuthPolicy()
}

func trusted(prefixes []netip.Prefix, ip netip.Addr) bool {
	ip = ip.Unmap()
	for _, prefix := range prefixes {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

func remoteAddr(r *http.Request) (netip.Addr, bool) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, err := netip.ParseAddr(host)
	return ip.Unmap(), err == nil
}

// clientIP is the request's client address for audit and throttling
// (IAM-090). X-Forwarded-For is honoured only from a trusted peer, and is
// read right to left up to the first address that is not a trusted proxy.
func clientIP(r *http.Request, proxies []netip.Prefix) string {
	peer, ok := remoteAddr(r)
	if !ok {
		return peerIP(r.RemoteAddr)
	}
	if !trusted(proxies, peer) {
		return peer.String()
	}
	var hops []string
	for _, value := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(value, ",")...)
	}
	client := peer
	for i := len(hops) - 1; i >= 0; i-- {
		hop, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		client = hop.Unmap()
		if !trusted(proxies, client) {
			break
		}
	}
	return client.String()
}

// forwardAssertion reads the trusted headers. ok is false when forward-auth
// is off, the peer is not a trusted proxy or no user header is present; the
// headers are then ignored (IAM-046). A repeated user header is ambiguous.
func forwardAssertion(r *http.Request, policy ForwardAuthPolicy) (ForwardAuthAssertion, bool, error) {
	if !policy.Enabled || policy.UserHeader == "" {
		return ForwardAuthAssertion{}, false, nil
	}
	peer, ok := remoteAddr(r)
	if !ok || !trusted(policy.TrustedProxies, peer) {
		return ForwardAuthAssertion{}, false, nil
	}
	users := r.Header.Values(policy.UserHeader)
	if len(users) == 0 {
		return ForwardAuthAssertion{}, false, nil
	}
	if len(users) != 1 || strings.TrimSpace(users[0]) == "" {
		return ForwardAuthAssertion{}, false, ambiguousCredentials()
	}
	assertion := ForwardAuthAssertion{User: strings.TrimSpace(users[0])}
	if policy.GroupsHeader != "" {
		for _, value := range r.Header.Values(policy.GroupsHeader) {
			for _, group := range strings.Split(value, ",") {
				if group = strings.TrimSpace(group); group != "" {
					assertion.Groups = append(assertion.Groups, group)
				}
			}
		}
	}
	if policy.EmailHeader != "" {
		assertion.Email = strings.TrimSpace(r.Header.Get(policy.EmailHeader))
	}
	if policy.NameHeader != "" {
		assertion.Name = strings.TrimSpace(r.Header.Get(policy.NameHeader))
	}
	return assertion, true, nil
}

func ambiguousCredentials() error {
	return &Problem{Status: 400, Code: "ambiguous_credentials", Detail: "The request carries credentials for more than one user."}
}

// authenticate resolves the request's credential: a header credential, the
// session cookie or, from a trusted proxy with forward-auth enabled, the
// trusted user header. A trusted user header together with a credential
// for a different user is refused (IAM-048).
func (s *server) authenticate(r *http.Request) (access.Principal, string, error) {
	backend, policy := s.forwardAuth()
	assertion, asserted, err := forwardAssertion(r, policy)
	if err != nil {
		return access.Principal{}, "", err
	}
	if !asserted {
		return s.authenticateCredential(r)
	}
	cookies := r.CookiesNamed(sessionCookie)
	hasCredential := headerCredential(r) || len(cookies) > 1 || (len(cookies) == 1 && cookies[0].Value != "")
	forwarded, err := backend.AuthenticateForwardAuth(r.Context(), assertion)
	if err != nil {
		return access.Principal{}, "", err
	}
	if forwarded.Authenticated() && forwarded.CredentialKind != CredentialForwardAuth {
		forwarded = access.Principal{}
	}
	if hasCredential {
		principal, token, err := s.authenticateCredential(r)
		if err != nil {
			return access.Principal{}, "", err
		}
		if !forwarded.Authenticated() || forwarded.UserID != principal.UserID {
			return access.Principal{}, "", ambiguousCredentials()
		}
		return principal, token, nil
	}
	if !forwarded.Authenticated() {
		return access.Principal{}, "", &Problem{Status: 401, Code: "unauthenticated", Detail: "A valid session or API key is required."}
	}
	return forwarded, "", nil
}

func (s *server) forwardAuthSettings() (ForwardAuthBackend, error) {
	backend, _ := s.forwardAuth()
	if backend == nil {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not support forward-auth."}
	}
	return backend, nil
}

func (s *server) GetForwardAuthSettings(ctx context.Context, _ gen.GetForwardAuthSettingsRequestObject) (gen.GetForwardAuthSettingsResponseObject, error) {
	backend, err := s.forwardAuthSettings()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetForwardAuthSettings(ctx)
	return gen.GetForwardAuthSettings200JSONResponse(body), err
}

func (s *server) ReplaceForwardAuthSettings(ctx context.Context, req gen.ReplaceForwardAuthSettingsRequestObject) (gen.ReplaceForwardAuthSettingsResponseObject, error) {
	backend, err := s.forwardAuthSettings()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceForwardAuthSettings(ctx, *req.Body)
	return gen.ReplaceForwardAuthSettings200JSONResponse(body), err
}
