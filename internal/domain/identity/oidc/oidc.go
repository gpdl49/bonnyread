// Package oidc is the OpenID Connect relying party for sign-in
// (10-identity-and-access.md §OIDC, IAM-030–IAM-039).
//
// It runs the authorisation code flow with PKCE (S256), state and nonce
// (IAM-031), validates ID tokens against the provider's JWKS, fetches
// userinfo only when mapped claims are missing, and resolves dotted claim
// paths (IAM-033). Discovery failures are not fatal: the provider reports
// itself unavailable and retries with exponential backoff capped at 15
// minutes (IAM-032). TLS verification is always on (IAM-004); a provider may
// add a custom CA bundle.
package oidc

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

const (
	// JWKSRefreshInterval bounds JWKS refetches for unknown key ids (IAM-031).
	JWKSRefreshInterval = time.Minute
	// MaxBackoff caps the discovery retry delay (IAM-032).
	MaxBackoff   = 15 * time.Minute
	firstBackoff = 5 * time.Second
	clockSkew    = time.Minute
	maxBody      = 1 << 20
)

// ErrUnavailable reports a provider whose discovery has not succeeded.
var ErrUnavailable = errors.New("oidc: provider unavailable")

// ErrInvalidToken reports a token or token response that failed validation.
var ErrInvalidToken = errors.New("oidc: invalid token")

var signingAlgorithms = []jose.SignatureAlgorithm{
	jose.RS256, jose.RS384, jose.RS512, jose.PS256, jose.PS384, jose.PS512,
	jose.ES256, jose.ES384, jose.ES512, jose.EdDSA,
}

// Config is one configured provider (IAM-030).
type Config struct {
	Issuer       string
	ClientID     string
	ClientSecret string // empty for public clients
	Scopes       []string
	RedirectURL  string
	// CACertificates is an optional PEM bundle that replaces the system
	// roots for this provider (IAM-004).
	CACertificates string
	Proxy          *httpx.Proxy
}

// Metadata is the subset of the discovery document the relying party uses.
type Metadata struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	UserinfoEndpoint      string `json:"userinfo_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
	EndSessionEndpoint    string `json:"end_session_endpoint"`
}

type httpClient interface {
	Do(*http.Request) (*http.Response, error)
	CloseIdleConnections()
}

// Provider is a relying-party client for one provider. It is safe for
// concurrent use.
type Provider struct {
	config Config
	client httpClient
	now    func() time.Time

	mu        sync.Mutex
	metadata  *Metadata
	lastError error
	retryAt   time.Time
	backoff   time.Duration
	keys      jose.JSONWebKeySet
	keysAt    time.Time
}

// New returns a provider client. Discovery runs lazily on first use.
func New(config Config, now func() time.Time) (*Provider, error) {
	if now == nil {
		now = time.Now
	}
	issuer, err := url.Parse(config.Issuer)
	if err != nil || issuer.Scheme != "https" && !(issuer.Scheme == "http" && loopback(issuer.Hostname())) || issuer.Hostname() == "" || issuer.User != nil {
		return nil, errors.New("oidc: the issuer must be an https URL")
	}
	var roots *x509.CertPool
	if config.CACertificates != "" {
		roots = x509.NewCertPool()
		if !roots.AppendCertsFromPEM([]byte(config.CACertificates)) {
			return nil, errors.New("oidc: the CA bundle contains no PEM certificates")
		}
	}
	client, err := httpx.New(httpx.Policy{
		Purpose: "oidc", Class: httpx.AdminConfigured, Host: issuer.Hostname(),
		Proxy: config.Proxy, EnvironmentProxy: config.Proxy == nil, RootCAs: roots,
		Timeout: 15 * time.Second, MaxResponseBytes: maxBody, DisableRetries: true, UserAgent: "Go-http-client/1.1",
		DialTimeout: 30 * time.Second, TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 90 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	return &Provider{config: config, client: client, now: now}, nil
}

// WithHTTPClient replaces the HTTP client (tests with a TLS fixture).
func (p *Provider) WithHTTPClient(client *http.Client) *Provider {
	p.client = client
	return p
}

// CloseIdleConnections releases pooled connections.
func (p *Provider) CloseIdleConnections() { p.client.CloseIdleConnections() }

func loopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// Health reports the last discovery error, or nil when discovery succeeded.
func (p *Provider) Health() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.metadata != nil {
		return nil
	}
	if p.lastError == nil {
		return ErrUnavailable
	}
	return p.lastError
}

// Discover returns the provider metadata, fetching it when needed. A failed
// fetch is retried no earlier than the backoff allows.
func (p *Provider) Discover(ctx context.Context) (*Metadata, error) {
	p.mu.Lock()
	if p.metadata != nil {
		defer p.mu.Unlock()
		return p.metadata, nil
	}
	if now := p.now(); now.Before(p.retryAt) {
		err := p.lastError
		p.mu.Unlock()
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	p.mu.Unlock()

	metadata, err := p.fetchMetadata(ctx)

	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.lastError = err
		p.backoff = min(max(p.backoff*2, firstBackoff), MaxBackoff)
		p.retryAt = p.now().Add(p.backoff)
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	p.metadata, p.lastError, p.backoff, p.retryAt = metadata, nil, 0, time.Time{}
	return metadata, nil
}

func (p *Provider) fetchMetadata(ctx context.Context) (*Metadata, error) {
	var metadata Metadata
	if err := p.getJSON(ctx, strings.TrimSuffix(p.config.Issuer, "/")+"/.well-known/openid-configuration", "", &metadata); err != nil {
		return nil, fmt.Errorf("discovery: %w", err)
	}
	if metadata.Issuer != p.config.Issuer {
		return nil, errors.New("discovery: issuer does not match the configured issuer")
	}
	for name, endpoint := range map[string]string{"authorization_endpoint": metadata.AuthorizationEndpoint,
		"token_endpoint": metadata.TokenEndpoint, "jwks_uri": metadata.JWKSURI} {
		u, err := url.Parse(endpoint)
		if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && !(u.Scheme == "http" && loopback(u.Hostname()))) {
			return nil, fmt.Errorf("discovery: invalid %s", name)
		}
	}
	return &metadata, nil
}

func (p *Provider) getJSON(ctx context.Context, endpoint, bearer string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return endpointError("invalid provider request", err)
	}
	req.Header.Set("Accept", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return endpointError("provider request failed", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("provider returned HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(out); err != nil {
		return endpointError("invalid provider JSON response", err)
	}
	return nil
}

// PKCE holds the per-login secrets kept in the signed state cookie.
type PKCE struct {
	State, Nonce, Verifier string
}

// Challenge is the S256 code challenge of a verifier.
func Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// AuthorizationURL is the provider URL that starts the sign-in.
func (p *Provider) AuthorizationURL(ctx context.Context, login PKCE) (string, error) {
	metadata, err := p.Discover(ctx)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(metadata.AuthorizationEndpoint)
	if err != nil {
		return "", errors.New("invalid authorization endpoint")
	}
	query := u.Query()
	query.Set("response_type", "code")
	query.Set("client_id", p.config.ClientID)
	query.Set("redirect_uri", p.config.RedirectURL)
	query.Set("scope", strings.Join(p.config.Scopes, " "))
	query.Set("state", login.State)
	query.Set("nonce", login.Nonce)
	query.Set("code_challenge", Challenge(login.Verifier))
	query.Set("code_challenge_method", "S256")
	u.RawQuery = query.Encode()
	return u.String(), nil
}

// EndSessionURL is the RP-initiated logout URL, or "" when the provider does
// not advertise one (IAM-038).
func (p *Provider) EndSessionURL(ctx context.Context, postLogout string) string {
	metadata, err := p.Discover(ctx)
	if err != nil || metadata.EndSessionEndpoint == "" {
		return ""
	}
	u, err := url.Parse(metadata.EndSessionEndpoint)
	if err != nil {
		return ""
	}
	query := u.Query()
	query.Set("client_id", p.config.ClientID)
	if postLogout != "" {
		query.Set("post_logout_redirect_uri", postLogout)
	}
	u.RawQuery = query.Encode()
	return u.String()
}

// Claims are the validated ID token claims merged with userinfo claims.
type Claims map[string]any

// Subject is the `sub` claim.
func (c Claims) Subject() string {
	sub, _ := c["sub"].(string)
	return sub
}

// Exchange redeems an authorisation code with its PKCE verifier, validates
// the ID token (issuer, audience, expiry, nonce, signature) and, when any of
// the required claim paths is missing, merges userinfo claims (IAM-031).
func (p *Provider) Exchange(ctx context.Context, code string, login PKCE, required []string) (Claims, error) {
	metadata, err := p.Discover(ctx)
	if err != nil {
		return nil, err
	}
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", p.config.RedirectURL)
	form.Set("code_verifier", login.Verifier)
	form.Set("client_id", p.config.ClientID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, metadata.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, endpointError("invalid token request", err)
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if p.config.ClientSecret != "" {
		req.SetBasicAuth(url.QueryEscape(p.config.ClientID), url.QueryEscape(p.config.ClientSecret))
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, endpointError("token request failed", err)
	}
	defer resp.Body.Close()
	var token struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		IDToken     string `json:"id_token"`
	}
	if resp.StatusCode != http.StatusOK {
		return nil, tokenEndpointError(resp)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&token); err != nil || token.IDToken == "" {
		return nil, fmt.Errorf("%w: the token response has no ID token", ErrInvalidToken)
	}
	claims, err := p.VerifyIDToken(ctx, token.IDToken, login.Nonce)
	if err != nil {
		return nil, err
	}
	missing := slices.ContainsFunc(required, func(path string) bool { _, ok := Lookup(claims, path); return !ok })
	if missing && metadata.UserinfoEndpoint != "" && token.AccessToken != "" {
		var info Claims
		if err := p.getJSON(ctx, metadata.UserinfoEndpoint, token.AccessToken, &info); err != nil {
			return nil, fmt.Errorf("userinfo: %w", err)
		}
		// The userinfo subject must match the ID token (OIDC Core §5.3.4).
		if info.Subject() != claims.Subject() {
			return nil, fmt.Errorf("%w: userinfo subject mismatch", ErrInvalidToken)
		}
		for key, value := range info {
			if _, ok := claims[key]; !ok {
				claims[key] = value
			}
		}
	}
	return claims, nil
}

// VerifyIDToken checks the signature against the JWKS and the registered
// claims. An unknown key id refreshes the JWKS at most once per minute.
func (p *Provider) VerifyIDToken(ctx context.Context, raw, nonce string) (Claims, error) {
	metadata, err := p.Discover(ctx)
	if err != nil {
		return nil, err
	}
	signed, err := jose.ParseSigned(raw, signingAlgorithms)
	if err != nil || len(signed.Signatures) != 1 {
		return nil, fmt.Errorf("%w: malformed ID token", ErrInvalidToken)
	}
	header := signed.Signatures[0].Header
	key, err := p.key(ctx, metadata.JWKSURI, header.KeyID, header.Algorithm)
	if err != nil {
		return nil, err
	}
	payload, err := signed.Verify(key)
	if err != nil {
		return nil, fmt.Errorf("%w: bad signature", ErrInvalidToken)
	}
	var claims Claims
	decoder := json.NewDecoder(strings.NewReader(string(payload)))
	decoder.UseNumber()
	if err := decoder.Decode(&claims); err != nil {
		return nil, fmt.Errorf("%w: malformed claims", ErrInvalidToken)
	}
	now := p.now()
	switch {
	case claims["iss"] != p.config.Issuer:
		return nil, fmt.Errorf("%w: wrong issuer", ErrInvalidToken)
	case !audienceContains(claims["aud"], p.config.ClientID):
		return nil, fmt.Errorf("%w: wrong audience", ErrInvalidToken)
	case claims.Subject() == "":
		return nil, fmt.Errorf("%w: no subject", ErrInvalidToken)
	case nonce == "" || claims["nonce"] != nonce:
		return nil, fmt.Errorf("%w: nonce mismatch", ErrInvalidToken)
	}
	if azp, ok := claims["azp"].(string); ok && azp != p.config.ClientID {
		return nil, fmt.Errorf("%w: wrong authorised party", ErrInvalidToken)
	}
	exp, ok := numericDate(claims["exp"])
	if !ok || !now.Before(exp.Add(clockSkew)) {
		return nil, fmt.Errorf("%w: expired", ErrInvalidToken)
	}
	if iat, ok := numericDate(claims["iat"]); ok && iat.After(now.Add(clockSkew)) {
		return nil, fmt.Errorf("%w: issued in the future", ErrInvalidToken)
	}
	return claims, nil
}

func audienceContains(aud any, clientID string) bool {
	switch value := aud.(type) {
	case string:
		return value == clientID
	case []any:
		for _, item := range value {
			if item == clientID {
				return true
			}
		}
	}
	return false
}

func numericDate(value any) (time.Time, bool) {
	number, ok := value.(json.Number)
	if !ok {
		return time.Time{}, false
	}
	seconds, err := number.Float64()
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(int64(seconds), 0), true
}

func (p *Provider) key(ctx context.Context, jwksURI, kid, alg string) (*jose.JSONWebKey, error) {
	if found := p.cachedKey(kid, alg); found != nil {
		return found, nil
	}
	p.mu.Lock()
	recent := !p.keysAt.IsZero() && p.now().Sub(p.keysAt) < JWKSRefreshInterval
	p.mu.Unlock()
	if recent {
		return nil, fmt.Errorf("%w: unknown signing key", ErrInvalidToken)
	}
	var keys jose.JSONWebKeySet
	if err := p.getJSON(ctx, jwksURI, "", &keys); err != nil {
		return nil, fmt.Errorf("jwks: %w", err)
	}
	p.mu.Lock()
	p.keys, p.keysAt = keys, p.now()
	p.mu.Unlock()
	if found := p.cachedKey(kid, alg); found != nil {
		return found, nil
	}
	return nil, fmt.Errorf("%w: unknown signing key", ErrInvalidToken)
}

func (p *Provider) cachedKey(kid, alg string) *jose.JSONWebKey {
	p.mu.Lock()
	defer p.mu.Unlock()
	var candidates []jose.JSONWebKey
	if kid != "" {
		candidates = p.keys.Key(kid)
	} else {
		candidates = p.keys.Keys
	}
	for _, key := range candidates {
		if key.IsPublic() && (key.Use == "" || key.Use == "sig") && (key.Algorithm == "" || key.Algorithm == alg) {
			return &key
		}
	}
	return nil
}

// Lookup resolves a dotted claim path such as `realm_access.roles` (IAM-033).
func Lookup(claims Claims, path string) (any, bool) {
	var current any = map[string]any(claims)
	for part := range strings.SplitSeq(path, ".") {
		object, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		if current, ok = object[part]; !ok {
			return nil, false
		}
	}
	return current, true
}

// String resolves a claim path to a string.
func String(claims Claims, path string) string {
	value, _ := Lookup(claims, path)
	s, _ := value.(string)
	return s
}

// Bool resolves a claim path to a boolean; the string "true" counts.
func Bool(claims Claims, path string) bool {
	value, _ := Lookup(claims, path)
	switch v := value.(type) {
	case bool:
		return v
	case string:
		return v == "true"
	}
	return false
}

// Strings resolves a claim path to a list of strings. A single string is a
// one-element list, so both `groups: ["a"]` and `groups: "a"` work.
func Strings(claims Claims, path string) []string {
	value, _ := Lookup(claims, path)
	switch v := value.(type) {
	case string:
		return []string{v}
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
