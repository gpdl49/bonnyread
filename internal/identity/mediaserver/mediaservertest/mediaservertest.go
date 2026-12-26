// Package mediaservertest is a fixture plex.tv, Plex server, Jellyfin and
// Emby for tests. No real account is contacted.
package mediaservertest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
)

// PlexAccount is a plex.tv account reachable by Token.
type PlexAccount struct {
	ID       int64
	Username string
	Email    string
	// Resources are the servers the account can reach.
	Resources []PlexResource
}

// PlexResource is one entry of GET /api/v2/resources.
type PlexResource struct {
	ClientIdentifier string
	Owned, Home      bool
}

// Owner, Home and Shared are the ways an account can reach a server.
func Owner(machine string) PlexResource  { return PlexResource{ClientIdentifier: machine, Owned: true} }
func Home(machine string) PlexResource   { return PlexResource{ClientIdentifier: machine, Home: true} }
func Shared(machine string) PlexResource { return PlexResource{ClientIdentifier: machine} }

// PlexTV is a fixture plex.tv serving /api/v2/user and /api/v2/resources,
// and, for the server at the same origin, /identity.
type PlexTV struct {
	Server *httptest.Server
	// MachineIdentifier is reported by /identity.
	MachineIdentifier string

	mu       sync.Mutex
	accounts map[string]PlexAccount
	// Requests counts requests; QueryTokens counts requests that carried a
	// token in the query string, which the client must never do.
	Requests    int
	QueryTokens int
	// Down makes every endpoint return 503.
	Down bool
}

// NewPlexTV starts a fixture plex.tv; close it with Server.Close.
func NewPlexTV(machine string) *PlexTV {
	p := &PlexTV{MachineIdentifier: machine, accounts: map[string]PlexAccount{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v2/user", func(w http.ResponseWriter, r *http.Request) {
		account, ok := p.account(w, r)
		if !ok {
			return
		}
		writeJSON(w, map[string]any{"id": account.ID, "uuid": "uuid-" + account.Username, "username": account.Username,
			"title": account.Username, "email": account.Email})
	})
	mux.HandleFunc("GET /api/v2/resources", func(w http.ResponseWriter, r *http.Request) {
		account, ok := p.account(w, r)
		if !ok {
			return
		}
		out := []map[string]any{{"name": "Player", "clientIdentifier": "player-1", "provides": "client,player", "owned": true}}
		for _, resource := range account.Resources {
			out = append(out, map[string]any{"name": "Server", "product": "Plex Media Server", "provides": "server",
				"clientIdentifier": resource.ClientIdentifier, "owned": resource.Owned, "home": resource.Home})
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /identity", func(w http.ResponseWriter, r *http.Request) {
		if p.down(w, r) {
			return
		}
		writeJSON(w, map[string]any{"MediaContainer": map[string]any{"size": 0, "claimed": true, "machineIdentifier": p.MachineIdentifier}})
	})
	p.Server = httptest.NewServer(mux)
	return p
}

// URL is the fixture's origin, for both plex.tv and the Plex server.
func (p *PlexTV) URL() string { return p.Server.URL }

// SetAccount makes token sign in as account; replacing it changes the
// account's resources for later checks.
func (p *PlexTV) SetAccount(token string, account PlexAccount) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.accounts[token] = account
}

// SetDown makes the fixture fail with 503.
func (p *PlexTV) SetDown(down bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Down = down
}

func (p *PlexTV) down(w http.ResponseWriter, r *http.Request) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Requests++
	if r.URL.Query().Has("X-Plex-Token") {
		p.QueryTokens++
	}
	if p.Down {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}
	return p.Down
}

func (p *PlexTV) account(w http.ResponseWriter, r *http.Request) (PlexAccount, bool) {
	if p.down(w, r) {
		return PlexAccount{}, false
	}
	if r.Header.Get("X-Plex-Client-Identifier") == "" || r.Header.Get("X-Plex-Product") == "" {
		http.Error(w, "missing client headers", http.StatusBadRequest)
		return PlexAccount{}, false
	}
	p.mu.Lock()
	account, ok := p.accounts[r.Header.Get("X-Plex-Token")]
	p.mu.Unlock()
	if !ok {
		http.Error(w, `{"errors":[{"code":1001,"message":"User could not be authenticated"}]}`, http.StatusUnauthorized)
		return PlexAccount{}, false
	}
	return account, true
}

// JellyfinUser is an account on a fixture Jellyfin or Emby server.
type JellyfinUser struct {
	ID, Name, Password string
	Admin, Disabled    bool
}

// Jellyfin is a fixture Jellyfin or Emby server serving
// POST /Users/AuthenticateByName and POST /Sessions/Logout.
type Jellyfin struct {
	Server   *httptest.Server
	ServerID string

	mu     sync.Mutex
	users  map[string]JellyfinUser
	tokens map[string]bool
	issued int
	// Logouts counts ended access tokens.
	Logouts int
	// MissingHeader counts sign-ins without X-Emby-Authorization.
	MissingHeader int
}

// NewJellyfin starts a fixture server with the given server id. Emby speaks
// the same API.
func NewJellyfin(serverID string) *Jellyfin {
	j := &Jellyfin{ServerID: serverID, users: map[string]JellyfinUser{}, tokens: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /Users/AuthenticateByName", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("X-Emby-Authorization"), "MediaBrowser ") {
			j.mu.Lock()
			j.MissingHeader++
			j.mu.Unlock()
			http.Error(w, "missing authorization", http.StatusBadRequest)
			return
		}
		var body struct{ Username, Pw string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		j.mu.Lock()
		user, ok := j.users[strings.ToLower(body.Username)]
		j.issued++
		token := "token-" + user.ID + "-" + strconv.Itoa(j.issued)
		if ok && user.Password == body.Pw && !user.Disabled {
			j.tokens[token] = true
		}
		j.mu.Unlock()
		if !ok || user.Password != body.Pw || user.Disabled {
			http.Error(w, "Error processing request.", http.StatusUnauthorized)
			return
		}
		writeJSON(w, map[string]any{
			"User": map[string]any{"Id": user.ID, "Name": user.Name, "ServerId": j.ServerID,
				"Policy": map[string]any{"IsAdministrator": user.Admin, "IsDisabled": user.Disabled}},
			"AccessToken": token, "ServerId": j.ServerID,
		})
	})
	mux.HandleFunc("POST /Sessions/Logout", func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get("X-Emby-Token")
		j.mu.Lock()
		defer j.mu.Unlock()
		if !j.tokens[token] {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		delete(j.tokens, token)
		j.Logouts++
		w.WriteHeader(http.StatusNoContent)
	})
	j.Server = httptest.NewServer(mux)
	return j
}

// URL is the server's base URL.
func (j *Jellyfin) URL() string { return j.Server.URL }

// SetUser adds or replaces a user, keyed by its name.
func (j *Jellyfin) SetUser(user JellyfinUser) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.users[strings.ToLower(user.Name)] = user
}

// RemoveUser deletes a user.
func (j *Jellyfin) RemoveUser(name string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	delete(j.users, strings.ToLower(name))
}

// LiveTokens is the number of access tokens that were not ended.
func (j *Jellyfin) LiveTokens() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return len(j.tokens)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
