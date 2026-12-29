package mediaserver_test

import (
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/identity/mediaserver"
	"github.com/gpdl49/bonnyread/internal/domain/identity/mediaserver/mediaservertest"
)

const machine = "fixture-machine"

func plexClient(t *testing.T, plex *mediaservertest.PlexTV) *mediaserver.Client {
	t.Helper()
	client, err := mediaserver.New(mediaserver.Config{Kind: mediaserver.Plex, URL: plex.URL(), MachineIdentifier: machine,
		ClientIdentifier: "test-instance", PlexTVOrigin: plex.URL()})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestVerifyPlexAccess(t *testing.T) {
	plex := mediaservertest.NewPlexTV(machine)
	t.Cleanup(plex.Server.Close)
	plex.SetAccount("owner-token", mediaservertest.PlexAccount{ID: 1, Username: "owner", Resources: []mediaservertest.PlexResource{mediaservertest.Owner(machine)}})
	plex.SetAccount("home-token", mediaservertest.PlexAccount{ID: 2, Username: "kid", Resources: []mediaservertest.PlexResource{mediaservertest.Home(machine)}})
	plex.SetAccount("shared-token", mediaservertest.PlexAccount{ID: 3, Username: "friend", Email: "f@example.test",
		Resources: []mediaservertest.PlexResource{mediaservertest.Owner("other-machine"), mediaservertest.Shared(machine)}})
	plex.SetAccount("stranger-token", mediaservertest.PlexAccount{ID: 4, Username: "stranger", Resources: []mediaservertest.PlexResource{mediaservertest.Owner("other-machine")}})
	client := plexClient(t, plex)
	for token, want := range map[string]mediaserver.Account{
		"owner-token":  {ID: "1", Username: "owner", Access: mediaserver.AccessOwner},
		"home-token":   {ID: "2", Username: "kid", Access: mediaserver.AccessHome},
		"shared-token": {ID: "3", Username: "friend", Email: "f@example.test", Access: mediaserver.AccessShared},
	} {
		got, err := client.VerifyPlex(t.Context(), token)
		if err != nil || got != want {
			t.Errorf("%s: got %+v, %v; want %+v", token, got, err, want)
		}
	}
	got, err := client.VerifyPlex(t.Context(), "stranger-token")
	if !errors.Is(err, mediaserver.ErrNoAccess) || got.ID != "4" {
		t.Fatalf("stranger: %+v, %v", got, err)
	}
	if _, err := client.VerifyPlex(t.Context(), "forged"); !errors.Is(err, mediaserver.ErrInvalidCredentials) {
		t.Fatalf("forged token: %v", err)
	}
	if _, err := client.VerifyPlex(t.Context(), ""); !errors.Is(err, mediaserver.ErrInvalidCredentials) {
		t.Fatalf("empty token: %v", err)
	}
	if plex.QueryTokens != 0 {
		t.Fatal("the token was sent in the query string")
	}
	plex.SetDown(true)
	if _, err := client.VerifyPlex(t.Context(), "owner-token"); !errors.Is(err, mediaserver.ErrUnavailable) {
		t.Fatalf("plex.tv down: %v", err)
	}
	plex.SetDown(false)
	id, err := client.PlexMachineIdentifier(t.Context())
	if err != nil || id != machine {
		t.Fatalf("machine identifier %q: %v", id, err)
	}
}

func TestAuthenticateByName(t *testing.T) {
	for _, kind := range []mediaserver.Kind{mediaserver.Jellyfin, mediaserver.Emby} {
		t.Run(string(kind), func(t *testing.T) {
			server := mediaservertest.NewJellyfin("server-" + string(kind))
			t.Cleanup(server.Server.Close)
			server.SetUser(mediaservertest.JellyfinUser{ID: "u1", Name: "Dana", Password: "pw-dana"})
			server.SetUser(mediaservertest.JellyfinUser{ID: "u2", Name: "Root", Password: "pw-root", Admin: true})
			client, err := mediaserver.New(mediaserver.Config{Kind: kind, URL: server.URL() + "/", ClientIdentifier: "test-instance", Version: "1.0"})
			if err != nil {
				t.Fatal(err)
			}
			got, err := client.AuthenticateByName(t.Context(), "dana", "pw-dana")
			want := mediaserver.Account{ID: "u1", Username: "Dana", ServerID: "server-" + string(kind), Access: mediaserver.AccessUser}
			if err != nil || got != want {
				t.Fatalf("got %+v, %v", got, err)
			}
			if got, err := client.AuthenticateByName(t.Context(), "Root", "pw-root"); err != nil || got.Access != mediaserver.AccessAdmin {
				t.Fatalf("admin: %+v, %v", got, err)
			}
			if _, err := client.AuthenticateByName(t.Context(), "dana", "wrong"); !errors.Is(err, mediaserver.ErrInvalidCredentials) {
				t.Fatalf("wrong password: %v", err)
			}
			if server.LiveTokens() != 0 || server.Logouts != 2 || server.MissingHeader != 0 {
				t.Fatalf("tokens left %d, logouts %d, missing header %d", server.LiveTokens(), server.Logouts, server.MissingHeader)
			}
		})
	}
}

// TestNoRedirectsAndTLSVerification: a redirect is not followed, so the
// password is never replayed elsewhere, and an untrusted certificate fails
// unless its CA is configured (IAM-004).
func TestNoRedirectsAndTLSVerification(t *testing.T) {
	var followed bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { followed = true }))
	t.Cleanup(target.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)
	client, err := mediaserver.New(mediaserver.Config{Kind: mediaserver.Jellyfin, URL: redirect.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.AuthenticateByName(t.Context(), "dana", "pw"); !errors.Is(err, mediaserver.ErrUnavailable) || followed {
		t.Fatalf("redirect: %v, followed %v", err, followed)
	}

	tlsServer := mediaservertest.NewJellyfin("tls")
	tlsServer.Server.Close()
	secure := httptest.NewTLSServer(tlsServer.Server.Config.Handler)
	t.Cleanup(secure.Close)
	tlsServer.SetUser(mediaservertest.JellyfinUser{ID: "u1", Name: "dana", Password: "pw"})
	client, err = mediaserver.New(mediaserver.Config{Kind: mediaserver.Jellyfin, URL: secure.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.AuthenticateByName(t.Context(), "dana", "pw"); !errors.Is(err, mediaserver.ErrUnavailable) {
		t.Fatalf("untrusted certificate: %v", err)
	}
	bundle := certificatePEM(secure)
	client, err = mediaserver.New(mediaserver.Config{Kind: mediaserver.Jellyfin, URL: secure.URL, CACertificates: bundle})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.AuthenticateByName(t.Context(), "dana", "pw"); err != nil {
		t.Fatalf("with the CA bundle: %v", err)
	}
	if _, err := mediaserver.New(mediaserver.Config{Kind: mediaserver.Jellyfin, URL: secure.URL, CACertificates: "not pem"}); err == nil {
		t.Fatal("an invalid CA bundle was accepted")
	}
}

func TestValidateURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"http://192.168.1.10:8096": true, "https://jellyfin.example/base": true,
		"ftp://x": false, "http://": false, "https://user:pw@host": false, "https://host/?a=1": false, "https://host/#x": false, "host:8096": false,
	} {
		if err := mediaserver.ValidateURL(raw); (err == nil) != ok {
			t.Errorf("%s: %v", raw, err)
		}
	}
	if _, err := mediaserver.New(mediaserver.Config{Kind: "kodi", URL: "http://x"}); err == nil || !strings.Contains(err.Error(), "kind") {
		t.Fatalf("unknown kind: %v", err)
	}
}

func certificatePEM(server *httptest.Server) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
}
