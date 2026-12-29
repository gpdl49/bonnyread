// Package oidctest is a fixture OpenID Connect provider for tests. It serves
// discovery, a JWKS, an authorisation endpoint that signs in a configured
// user without a form, a token endpoint that checks PKCE, and userinfo.
package oidctest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

// User is the account the authorisation endpoint signs in.
type User struct {
	Subject string
	// Claims are added to the ID token; UserinfoOnly claims are served only
	// by the userinfo endpoint.
	Claims       map[string]any
	UserinfoOnly map[string]any
}

type grant struct {
	user                       User
	clientID, redirect, nonce  string
	challenge, challengeMethod string
	expires                    time.Time
}

// Provider is a running fixture provider.
type Provider struct {
	Server   *httptest.Server
	ClientID string
	Secret   string

	mu     sync.Mutex
	user   User
	grants map[string]grant
	key    *ecdsa.PrivateKey
	keyID  string
	tokens map[string]User
	// Tamper, when set, rewrites ID token claims before signing.
	Tamper func(map[string]any)
	// JWKSFetches counts JWKS requests.
	JWKSFetches atomic.Int32
	// Down makes discovery return 503.
	Down atomic.Bool
	// Now is the clock for token times; nil uses time.Now.
	Now func() time.Time
}

func (p *Provider) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// New starts a provider on loopback HTTP. Close it with Server.Close.
func New(clientID, secret string) *Provider {
	p := &Provider{ClientID: clientID, Secret: secret, grants: map[string]grant{}, tokens: map[string]User{}}
	p.RotateKey()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", p.discovery)
	mux.HandleFunc("GET /jwks", p.jwks)
	mux.HandleFunc("GET /authorize", p.authorize)
	mux.HandleFunc("POST /token", p.token)
	mux.HandleFunc("GET /userinfo", p.userinfo)
	p.Server = httptest.NewServer(mux)
	return p
}

// Issuer is the provider's issuer URL.
func (p *Provider) Issuer() string { return p.Server.URL }

// SetUser chooses the account the next authorisation signs in.
func (p *Provider) SetUser(user User) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.user = user
}

// RotateKey replaces the signing key and key id.
func (p *Provider) RotateKey() {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.key, p.keyID = key, rand.Text()[:8]
}

func (p *Provider) discovery(w http.ResponseWriter, _ *http.Request) {
	if p.Down.Load() {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, map[string]any{
		"issuer": p.Issuer(), "authorization_endpoint": p.Issuer() + "/authorize", "token_endpoint": p.Issuer() + "/token",
		"userinfo_endpoint": p.Issuer() + "/userinfo", "jwks_uri": p.Issuer() + "/jwks",
		"end_session_endpoint": p.Issuer() + "/logout", "code_challenge_methods_supported": []string{"S256"},
	})
}

func (p *Provider) jwks(w http.ResponseWriter, _ *http.Request) {
	p.JWKSFetches.Add(1)
	p.mu.Lock()
	key := jose.JSONWebKey{Key: &p.key.PublicKey, KeyID: p.keyID, Algorithm: string(jose.ES256), Use: "sig"}
	p.mu.Unlock()
	writeJSON(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{key}})
}

// authorize signs in the configured user and redirects with a code.
func (p *Provider) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("response_type") != "code" || q.Get("client_id") != p.ClientID || q.Get("code_challenge_method") != "S256" ||
		q.Get("code_challenge") == "" || q.Get("state") == "" || q.Get("nonce") == "" {
		http.Error(w, "bad authorisation request", http.StatusBadRequest)
		return
	}
	code := rand.Text()
	p.mu.Lock()
	p.grants[code] = grant{user: p.user, clientID: q.Get("client_id"), redirect: q.Get("redirect_uri"), nonce: q.Get("nonce"),
		challenge: q.Get("code_challenge"), challengeMethod: q.Get("code_challenge_method"), expires: p.now().Add(time.Minute)}
	p.mu.Unlock()
	target, err := url.Parse(q.Get("redirect_uri"))
	if err != nil {
		http.Error(w, "bad redirect", http.StatusBadRequest)
		return
	}
	back := target.Query()
	back.Set("code", code)
	back.Set("state", q.Get("state"))
	target.RawQuery = back.Encode()
	http.Redirect(w, r, target.String(), http.StatusFound)
}

func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	if id, secret, ok := r.BasicAuth(); p.Secret != "" && (!ok || id != p.ClientID || secret != p.Secret) {
		http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
		return
	}
	code := r.PostForm.Get("code")
	p.mu.Lock()
	g, ok := p.grants[code]
	delete(p.grants, code)
	p.mu.Unlock()
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if !ok || p.now().After(g.expires) || r.PostForm.Get("grant_type") != "authorization_code" ||
		r.PostForm.Get("redirect_uri") != g.redirect || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		return
	}
	now := p.now()
	claims := map[string]any{"iss": p.Issuer(), "sub": g.user.Subject, "aud": p.ClientID, "nonce": g.nonce,
		"iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix()}
	maps.Copy(claims, g.user.Claims)
	if p.Tamper != nil {
		p.Tamper(claims)
	}
	idToken := p.Sign(claims)
	access := rand.Text()
	p.mu.Lock()
	p.tokens[access] = g.user
	p.mu.Unlock()
	writeJSON(w, map[string]any{"access_token": access, "token_type": "Bearer", "id_token": idToken, "expires_in": 300})
}

// Sign signs claims with the current key.
func (p *Provider) Sign(claims map[string]any) string {
	p.mu.Lock()
	key, kid := p.key, p.keyID
	p.mu.Unlock()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader(jose.HeaderKey("kid"), kid))
	if err != nil {
		panic(err)
	}
	payload, _ := json.Marshal(claims)
	signed, err := signer.Sign(payload)
	if err != nil {
		panic(err)
	}
	compact, err := signed.CompactSerialize()
	if err != nil {
		panic(err)
	}
	return compact
}

func (p *Provider) userinfo(w http.ResponseWriter, r *http.Request) {
	const prefix = "Bearer "
	header := r.Header.Get("Authorization")
	p.mu.Lock()
	user, ok := p.tokens[header[min(len(prefix), len(header)):]]
	p.mu.Unlock()
	if len(header) <= len(prefix) || !ok {
		http.Error(w, "unauthorised", http.StatusUnauthorized)
		return
	}
	info := map[string]any{"sub": user.Subject}
	maps.Copy(info, user.Claims)
	maps.Copy(info, user.UserinfoOnly)
	writeJSON(w, info)
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}
