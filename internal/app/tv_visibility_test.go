package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

var liveTVOpenAPIRoutes = map[string][]string{
	// Re-linking is an administrator action for both catalogue kinds (MET-062).
	"/api/v1/metadata/relink":                                  {"POST"},
	"/api/v1/tv/series/{seriesId}/seasons/{seasonId}/searches": {"POST"},
	"/api/v1/tv/season-searches/{jobId}":                       {"GET"},
	// Season pack grab from season recommendations (D30, EVL-090).
	"/api/v1/tv/season-searches/{jobId}/candidates/{candidateId}/grab": {"POST"},
	"/api/v1/metadata/tv/search":                                       {"GET"},
	"/api/v1/tv/series":                                                {"GET", "POST"},
	"/api/v1/tv/series/{seriesId}":                                     {"GET"},
	"/api/v1/tv/series/{seriesId}/refresh":                             {"POST"},
	"/api/v1/tv/series/{seriesId}/series-type":                         {"PUT"},
	"/api/v1/tv/series/{seriesId}/episodes/{episodeId}/monitoring":     {"PUT"},
	"/api/v1/tv/wanted":                                                {"GET"},
	"/api/v1/tv/series/{seriesId}/episodes/{episodeId}/searches":       {"POST"},
	"/api/v1/tv/searches/{searchId}/results":                           {"GET"},
	"/api/v1/tv/searches/{searchId}/results/{resultId}/grab":           {"POST"},
	"/api/v1/tv/pack-reservations":                                     {"GET"},
	"/api/v1/tv/pack-reservations/{reservationId}/retry":               {"POST"},
	"/api/v1/tv/downloads":                                             {"GET"},
	"/api/v1/tv/downloads/{downloadId}/retry-import":                   {"POST"},
	// TV slot profile links (07-profiles PRF-085).
	"/api/v1/tv-slot-profiles":                    {"GET"},
	"/api/v1/tv-slot-profiles/{slotDefinitionId}": {"PUT"},
	// TV library import of existing folders (06-import IMP-084).
	"/api/v1/tv/library-import/proposals":       {"GET"},
	"/api/v1/tv/library-import":                 {"POST"},
	"/api/v1/tv-delay-slots":                    {"GET"},
	"/api/v1/tv-delay-slots/{slotDefinitionId}": {"PUT"},
	// Requester TV discovery (MET-100, IAM-062), served by internal/api/requestadapter.
	"/api/v1/discover/tv":                             {"GET"},
	"/api/v1/discover/tv/search":                      {"GET"},
	"/api/v1/discover/tv/{tmdbId}/request-target":     {"GET"},
	"/api/v1/discover/tv/{tmdbId}/related/{relation}": {"GET"},
	"/api/v1/discover/lists/tv/{list}":                {"GET"},
}

var tvCatalogOpenAPIFields = map[string][]string{
	// The indexer catalogue names each driver's search parameters per kind.
	"#/components/schemas/IndexerSearchParameters": {"tv"},
	"#/components/schemas/TVPackHeldClaim":         {"episode"},
	"#/components/schemas/TVSeasonCandidate":       {"episodes"},
	"#/components/schemas/TVSeriesDetails":         {"series"},
	"#/components/schemas/TVSeason":                {"episodes"},
	"#/components/schemas/TVWantedEpisode":         {"episode"},
	// Re-link previews explain how the live TV action maps individual episodes.
	"#/components/schemas/MetadataRelinkImpact": {"episodes"},
	// A missing TV file names the episodes it held (IMP-080).
	"#/components/schemas/MissingFile": {"episodes"},
	// A pack notification template names the series and its episodes (DLD-088).
	"#/components/schemas/NotificationSeasonPack": {"series", "episodes"},
	// An adopted or unmatched file names the episodes it holds (IMP-084).
	"#/components/schemas/TVLibraryImportFile": {"episodes"},
}

func TestTVOpenAPIExposureMatchesLiveRoutes(t *testing.T) {
	spec, err := gen.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	var document any
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	for name, methods := range liveTVOpenAPIRoutes {
		path := spec.Paths.Find(name)
		if path == nil || len(path.Operations()) != len(methods) {
			t.Fatalf("unexpected live TV operations at %s", name)
		}
		for _, method := range methods {
			if path.Operations()[method] == nil {
				t.Errorf("missing %s %s", method, name)
			}
		}
	}
	checkTVOpenAPIValue(t, document, "#")
}

// tvEnumValueLocations are the enums outside the live TV routes that may
// carry a TV media or item kind, because the operations using them return
// the same TV rows as a live TV route (the cross-kind wanted list mirrors
// GET /api/v1/tv/wanted).
var tvEnumValueLocations = map[string]bool{
	"#/components/schemas/ScopeKind/enum":                             true,
	"#/components/schemas/MetadataRelinkRequest/properties/kind/enum": true,
	// The indexer catalogue filters trackers that carry TV (D38, ACQ-162).
	"#/paths//api/v1/indexer-catalogue/get/parameters/schema/enum": true,
	// Profile tests score the tv domain of TV slot profiles, which are live
	// (PRF-090, PRF-092, PRF-093).
	"#/components/schemas/ProfileTestDomain/enum":               true,
	"#/components/parameters/WantedMediaKind/schema/enum":       true,
	"#/components/schemas/WantedItem/properties/mediaKind/enum": true,
	"#/components/schemas/WantedItem/properties/itemKind/enum":  true,
	// Backlog rules search the same wanted rows of every media kind.
	"#/components/schemas/BacklogRuleInput/properties/mediaKind/enum": true,
	// Library scans and missing files cover TV roots (IMP-079, IMP-080).
	"#/components/schemas/LibraryMediaKind/enum": true,
	// Import lists add TV series and movies through the live TV placement
	// (DOM-094, Flow 4.6).
	"#/components/schemas/ImportList/properties/mediaKind/enum":      true,
	"#/components/schemas/ImportListInput/properties/mediaKind/enum": true,
	// Naming schemes have a movie or TV kind; TV schemes name episode
	// files on the live TV import routes (IMP-067, IMP-097).
	"#/components/parameters/NamingKind/schema/enum":                 true,
	"#/components/schemas/NamingScheme/properties/kind/enum":         true,
	"#/components/schemas/NamingSchemeInput/properties/kind/enum":    true,
	"#/components/schemas/NamingPreviewRequest/properties/kind/enum": true,
	// Rename plans list TV episode files beside movie files (IMP-068).
	"#/components/schemas/RenamePlanEntry/properties/kind/enum": true,
	// TV requests, their quotas and notifications, and issues on TV Titles
	// (DOM-065 to DOM-070, DOM-112), served by internal/api/requestadapter.
	"#/components/parameters/QuotaPolicyKind/schema/enum":                    true,
	"#/components/schemas/RequestQuotas/propertyNames/enum":                  true,
	"#/components/schemas/UserRequest/properties/mediaKind/enum":             true,
	"#/components/schemas/RequestExternalTarget/properties/mediaKind/enum":   true,
	"#/components/schemas/NotificationRequestData/properties/mediaKind/enum": true,
	"#/components/schemas/Issue/properties/mediaKind/enum":                   true,
	// The slots a caller may request TV in (IAM-068).
	"#/paths//api/v1/users/me/request-slots/{kind}/get/parameters/schema/enum": true,
	// Download and file-content policies apply to the live TV downloads
	// (05-downloads DLD-056, DLD-062).
	"#/components/schemas/DownloadPolicyScope/properties/mediaKinds/items/enum": true,
	// Processing rules hold the live TV downloads too (05-downloads DLD-075).
	"#/components/schemas/ProcessingRuleScope/properties/mediaKinds/items/enum": true,
	"#/components/schemas/FileContentPolicy/properties/mediaKind/enum":          true,
	// Download targets list the live TV episode downloads (DLD-048).
	"#/components/schemas/DownloadTargetRow/properties/kind/enum": true,
}

func checkTVOpenAPIValue(t *testing.T, value any, location string) {
	t.Helper()
	switch value := value.(type) {
	case map[string]any:
		for key, child := range value {
			if location == "#/paths" && liveTVOpenAPIRoutes[key] != nil {
				continue
			}
			field := location + "/" + key
			if isTVIdentifier(key) && !slices.Contains(tvCatalogOpenAPIFields[strings.TrimSuffix(location, "/properties")], key) {
				t.Errorf("unreleased TV identifier %q at %s", key, location)
			}
			switch key {
			case "description", "summary", "example", "examples":
				continue
			}
			checkTVOpenAPIValue(t, child, field)
		}
	case []any:
		for _, child := range value {
			checkTVOpenAPIValue(t, child, location)
		}
	case string:
		if (value == "tv" || value == "episode") && tvEnumValueLocations[location] ||
			value == "tv_download" && location == "#/components/schemas/ResourceChangedEvent/properties/resource/enum" ||
			// TV library import refuses a series that is already placed (IMP-084).
			value == "tv_series_placed" && location == "#/components/schemas/Problem/properties/code/enum" ||
			value == "unsupported_series" && location == "#/components/schemas/RequestFulfilmentReason/enum" {
			return
		}
		if isTVIdentifier(value) && !slices.Contains(tvCatalogOpenAPIFields[strings.TrimSuffix(location, "/required")], value) {
			t.Errorf("unreleased TV value %q at %s", value, location)
		}
	}
}

func isTVIdentifier(value string) bool {
	for _, token := range strings.FieldsFunc(strings.ToLower(value), func(r rune) bool {
		return strings.ContainsRune("/:_-", r)
	}) {
		switch token {
		case "tv", "series", "episode", "episodes":
			return true
		}
	}
	return false
}

func TestTVAbsentFromMovieRootsAndPermissionDefaults(t *testing.T) {
	ctx := t.Context()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"downloads", "movies", "television"} {
		if err := os.Mkdir(filepath.Join(base, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	passwordFile := filepath.Join(base, "owner")
	if err := os.WriteFile(passwordFile, []byte("synthetic owner passphrase"), 0600); err != nil {
		t.Fatal(err)
	}
	config := Config{
		StateDir: filepath.Join(base, "state"), DownloadDir: filepath.Join(base, "downloads"),
		LibraryDir: filepath.Join(base, "movies"), OwnerName: "owner", OwnerPasswordFile: passwordFile,
		IndexerOrigin: "http://127.0.0.1:1", IndexerKey: "fixture-indexer",
		NZBFastOrigin: "http://127.0.0.1:1", NZBFastKey: "fixture-downloader",
	}
	db, err := store.Open(ctx, config.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.CreateTVSeries(ctx, store.TVSeriesInput{TVDBID: 1, Title: "Synthetic Station"}); err != nil {
		t.Fatal(err)
	}
	tvPath := filepath.Join(base, "television")
	marker := uuid.New()
	tvRoot, err := os.OpenRoot(tvPath)
	if err != nil {
		t.Fatal(err)
	}
	defer tvRoot.Close()
	if err := placement.CreateMarker(tvRoot, marker); err != nil {
		t.Fatal(err)
	}
	if err := db.Catalog.RootFolder.Create().SetID("fixture-unreleased-root").SetPath(tvPath).
		SetMediaKind(rootfolder.MediaKindTv).SetMarker(marker).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	accounts := make(map[user.Role]string)
	for _, role := range []user.Role{user.RoleOwner, user.RoleAdmin, user.RoleManager,
		user.RoleMember, user.RoleRequester, user.RoleViewer, user.RoleService} {
		value := string(role)
		kind := user.KindHuman
		if role == user.RoleService {
			kind = user.KindService
		}
		id := uuid.NewString()
		if err := db.Catalog.User.Create().SetID(id).SetKind(kind).SetRole(role).
			SetUsername(value).SetUsernameFolded(value).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		accounts[role] = id
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	core, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer core.Close()
	roots, err := core.ListRootFolders(ctx)
	if err != nil || len(roots.Roots) != 1 || roots.Roots[0].Kind != gen.RootFolderMovie {
		t.Fatalf("first-live root folder listing: %v (%v)", roots.Roots, err)
	}

	for role, id := range accounts {
		principalContext := httpapi.WithPrincipal(ctx, access.Principal{
			UserID: id, CredentialKind: access.CredentialSession,
		})
		principal, err := core.GetPrincipal(principalContext)
		if err != nil {
			t.Fatal(err)
		}
		for _, permission := range principal.Permissions {
			if isTVIdentifier(permission) {
				t.Errorf("%s receives an unreleased TV permission %q", role, permission)
			}
		}
	}
	ownerContext := httpapi.WithPrincipal(ctx, access.Principal{
		UserID: accounts[user.RoleOwner], Grants: []string{"*"}, CredentialKind: access.CredentialSession,
	})
	for _, preset := range []gen.ApiKeyPreset{gen.Metrics, gen.Automation} {
		key, err := core.CreateAPIKey(ownerContext, gen.ApiKeyInput{Name: string(preset), Preset: &preset})
		if err != nil {
			t.Fatal(err)
		}
		for _, permission := range key.ApiKey.Permissions {
			if isTVIdentifier(permission) {
				t.Errorf("%s preset grants an unreleased TV permission %q", preset, permission)
			}
		}
	}
}
