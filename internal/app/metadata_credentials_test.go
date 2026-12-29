package app

import (
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/credentials"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

func TestMetadataCredentialsAPI(t *testing.T) {
	// Synthetic values only.
	const userKey = "synthetic-metadata-override-key"
	const userPIN = "synthetic-subscriber-pin"
	const token = "synthetic.metadata.bearer"

	h := openIdentityApp(t, nil)
	owner := h.login()
	h.addUser("ada", user.RoleAdmin)
	h.addUser("max", user.RoleManager)
	admin := cookieCredential(h.loginAs("ada"))
	manager := cookieCredential(h.loginAs("max"))

	noSecrets := func(body string) {
		t.Helper()
		for _, secret := range []string{userKey, userPIN, token} {
			if strings.Contains(body, secret) {
				t.Fatal("response contains a credential value")
			}
		}
	}
	list := func() map[gen.MetadataCredentialSource]gen.MetadataSourceCredentials {
		t.Helper()
		w := h.send("GET", "/api/v1/metadata/credentials", "", admin)
		h.expect(w, 200, "")
		noSecrets(w.Body.String())
		sources := map[gen.MetadataCredentialSource]gen.MetadataSourceCredentials{}
		for _, source := range decode[gen.MetadataCredentials](t, w).Sources {
			sources[source.Source] = source
		}
		return sources
	}

	// A default build has no project keys, so both sources are disabled.
	got := list()
	tvdb := got[gen.Tvdb]
	if len(got) != 2 || tvdb.ProjectKey || tvdb.UserKey || tvdb.Pin || !tvdb.PinSupported ||
		tvdb.Origin != gen.MetadataCredentialOriginNone || tvdb.Attribution.Url != "https://thetvdb.com" {
		t.Fatalf("initial credentials = %+v", got)
	}
	if got[gen.Tmdb].PinSupported {
		t.Fatal("TMDb does not take a PIN")
	}

	// Only principals with credential permissions may read or change them.
	h.expect(h.send("GET", "/api/v1/metadata/credentials", "", manager), 403, "forbidden")
	h.expect(h.send("PUT", "/api/v1/metadata/credentials/tvdb/api-key", `{"secret":"`+userKey+`"}`, manager), 403, "forbidden")
	h.expect(h.send("DELETE", "/api/v1/metadata/credentials/tvdb/pin", "", manager), 403, "forbidden")

	w := h.send("PUT", "/api/v1/metadata/credentials/tvdb/api-key", `{"secret":"`+userKey+`"}`, admin)
	h.expect(w, 200, "")
	noSecrets(w.Body.String())
	if body := decode[gen.MetadataSourceCredentials](t, w); !body.UserKey || body.Origin != gen.MetadataCredentialOriginUser {
		t.Fatalf("after override = %+v", body)
	}
	w = h.send("PUT", "/api/v1/metadata/credentials/tvdb/pin", `{"secret":"`+userPIN+`"}`, cookieCredential(owner))
	h.expect(w, 200, "")
	noSecrets(w.Body.String())
	if !list()[gen.Tvdb].Pin {
		t.Fatal("PIN presence not reported")
	}

	// Validation: TMDb takes no PIN, unknown sources and bad values fail.
	h.expect(h.send("PUT", "/api/v1/metadata/credentials/tmdb/pin", `{"secret":"`+userPIN+`"}`, admin), 422, "validation_failed")
	h.expect(h.send("PUT", "/api/v1/metadata/credentials/stashdb/api-key", `{"secret":"`+userKey+`"}`, admin), 400, "")
	h.expect(h.send("PUT", "/api/v1/metadata/credentials/tvdb/api-key", `{"secret":""}`, admin), 400, "")
	h.expect(h.send("PUT", "/api/v1/metadata/credentials/tvdb/api-key", `{"secret":"tab\tkey"}`, admin), 400, "")
	h.expect(h.send("PUT", "/api/v1/metadata/credentials/tvdb/api-key", `{}`, admin), 400, "")

	// The resolver sees the override and PIN; the token store caches a token.
	resolved, err := h.core.Credentials().TVDB(t.Context())
	if err != nil || resolved != (credentials.TVDB{APIKey: userKey, PIN: userPIN, Origin: credentials.OriginUser}) {
		t.Fatalf("resolver = %v, %v", resolved, err)
	}
	tokens := h.core.Credentials().TVDBTokens()
	if err := tokens.SaveToken(t.Context(), token, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	noSecrets(list()[gen.Tvdb].Attribution.Notice)

	// Removing the override drops the cached token and disables the source.
	h.expect(h.send("DELETE", "/api/v1/metadata/credentials/tvdb/api-key", "", admin), 204, "")
	h.expect(h.send("DELETE", "/api/v1/metadata/credentials/tvdb/api-key", "", admin), 204, "")
	if _, _, ok, err := tokens.Token(t.Context()); ok || err != nil {
		t.Fatalf("token after delete: ok=%t err=%v", ok, err)
	}
	if tvdb := list()[gen.Tvdb]; tvdb.UserKey || !tvdb.Pin || tvdb.Origin != gen.MetadataCredentialOriginNone {
		t.Fatalf("after delete = %+v", tvdb)
	}
	h.expect(h.send("DELETE", "/api/v1/metadata/credentials/tvdb/pin", "", admin), 204, "")

	// Audit rows name the source and kind and never the value; a no-op
	// delete records nothing.
	updated, deleted := h.audit("metadata_credential.updated"), h.audit("metadata_credential.deleted")
	if len(updated) != 2 || len(deleted) != 2 || updated[0].TargetID != "tvdb:api_key" || updated[1].TargetID != "tvdb:pin" ||
		updated[0].ActorUserID == "" || deleted[0].TargetID != "tvdb:api_key" || deleted[1].TargetID != "tvdb:pin" {
		t.Fatalf("audit rows: %d updated, %d deleted", len(updated), len(deleted))
	}
	for _, row := range append(updated, deleted...) {
		if row.Diff != nil {
			t.Fatal("credential audit rows must not carry a diff")
		}
	}
	if denied := h.audit("credential:update"); len(denied) != 1 {
		t.Fatalf("denied credential:update rows = %d", len(denied))
	}
}
