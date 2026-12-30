package app

import (
	"encoding/json"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
)

const (
	healthMovieCategory = `"bonnyread-movies":{"dir":"bonnyread-movies","nzb_name":false,"script":"None"}`
	healthTVCategory    = `"bonnyread-tv":{"dir":"bonnyread-tv","nzb_name":false,"script":"None"}`
)

type tvHealthFixture struct {
	*identityHarness
	owner    credential
	settings atomic.Pointer[string] // the live NZBFast settings; nil fails requests
}

func newTVHealthFixture(t *testing.T, tv bool) *tvHealthFixture {
	t.Helper()
	f := &tvHealthFixture{}
	client := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		settings := f.settings.Load()
		switch mode := r.URL.Query().Get("mode"); {
		case settings == nil:
			w.WriteHeader(http.StatusServiceUnavailable)
		case mode == "version":
			fmt.Fprintf(w, `{"nzbfast":%q}`, nzbfast.Version)
		case mode == "get_config":
			fmt.Fprint(w, *settings)
		default:
			t.Errorf("unexpected NZBFast mode %q", mode)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(client.Close)
	f.identityHarness = openIdentityApp(t, func(config *Config) {
		config.NZBFastOrigin = client.URL
		if tv {
			config.TVLibraryDir = filepath.Join(filepath.Dir(config.LibraryDir), "television")
			if err := os.Mkdir(config.TVLibraryDir, 0700); err != nil {
				t.Fatal(err)
			}
		}
	})
	f.owner = cookieCredential(f.login())
	f.categories(healthMovieCategory, healthTVCategory)
	return f
}

// categories serves healthy instance settings with these category entries.
func (f *tvHealthFixture) categories(entries ...string) {
	settings := strings.Replace(tvNZBFastConfig(f.config.DownloadDir, nzbfast.TVCategory),
		healthTVCategory, strings.Join(entries, ","), 1)
	f.settings.Store(&settings)
}

// issues runs the checks and returns their active issues by check ID. The
// service must stay ready and the TV issues must not reveal private values.
func (f *tvHealthFixture) issues(checks ...string) map[string]gen.HealthIssue {
	f.t.Helper()
	for _, id := range checks {
		if err := f.core.observability.health.RunCheck(f.t.Context(), id); err != nil {
			f.t.Fatalf("%s: %v", id, err)
		}
	}
	f.expect(f.send(http.MethodGet, "/readyz", "", credential{}), http.StatusNoContent, "")
	w := f.send(http.MethodGet, "/api/v1/health", "", f.owner)
	f.expect(w, http.StatusOK, "")
	found := map[string]gen.HealthIssue{}
	for _, issue := range decode[gen.HealthIssueList](f.t, w).Issues {
		if _, duplicate := found[issue.CheckId]; duplicate {
			f.t.Fatalf("%s has more than one issue: %s", issue.CheckId, w.Body)
		}
		found[issue.CheckId] = issue
		if !strings.HasPrefix(issue.CheckId, "tv_") {
			continue
		}
		body, err := json.Marshal(issue)
		if err != nil {
			f.t.Fatal(err)
		}
		for _, private := range []string{filepath.Dir(f.config.StateDir), f.config.NZBFastOrigin, f.config.NZBFastKey} {
			if strings.Contains(string(body), private) {
				f.t.Errorf("health issue reveals %q: %s", private, body)
			}
		}
	}
	return found
}

func TestTVRootMarkerHealth(t *testing.T) {
	f := newTVHealthFixture(t, true)
	root := f.config.TVLibraryDir
	marker := filepath.Join(root, placement.RootMarker)
	original, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if found := f.issues(tvRootHealthCheckID); len(found) != 0 {
		t.Fatalf("healthy TV root raised %+v", found)
	}
	foreign := uuid.NewString()
	for _, test := range []struct {
		name, reason   string
		permissions    bool
		damage, repair func()
	}{
		{name: "missing", reason: "missing_marker",
			damage: func() { must(os.Remove(marker)) }, repair: func() { must(os.WriteFile(marker, original, 0600)) }},
		{name: "foreign", reason: "marker_mismatch",
			damage: func() { must(os.WriteFile(marker, []byte(foreign+"\n"), 0600)) }, repair: func() { must(os.WriteFile(marker, original, 0600)) }},
		{name: "unreadable", reason: "marker_unreadable", permissions: true,
			damage: func() { must(os.Chmod(marker, 0)) }, repair: func() { must(os.Chmod(marker, 0600)) }},
		{name: "root absent", reason: "root_unavailable",
			damage: func() { must(os.Rename(root, root+"-away")) }, repair: func() { must(os.Rename(root+"-away", root)) }},
		{name: "root read-only", reason: "root_not_writable", permissions: true,
			damage: func() { must(os.Chmod(root, 0500)) }, repair: func() { must(os.Chmod(root, 0700)) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.permissions && os.Geteuid() == 0 {
				t.Skip("root ignores file permissions")
			}
			test.damage()
			t.Cleanup(func() {
				if t.Failed() {
					_ = os.Chmod(root, 0700)
				}
			})
			found := f.issues(tvRootHealthCheckID, "download_client")
			issue := found[tvRootHealthCheckID]
			if len(found) != 1 || issue.Code != health.CodeRootUnavailable || issue.Subject != "root_folder:"+tv.MonitoringRootID ||
				issue.Severity != gen.HealthError || issue.NodeId == nil || issue.Args["reason"] != test.reason {
				t.Errorf("issues = %+v, want one %s", found, test.reason)
			}
			if body := fmt.Sprint(issue.Args); strings.Contains(body, foreign) || strings.Contains(body, strings.TrimSpace(string(original))) {
				t.Errorf("issue reveals a marker value: %s", body)
			}
			test.repair()
			if found := f.issues(tvRootHealthCheckID); len(found) != 0 {
				t.Errorf("repaired TV root still raises %+v", found)
			}
		})
	}
	restored, err := f.core.store.Catalog.Event.Query().Where(event.Type(health.EventRestored)).Count(t.Context())
	if err != nil || restored == 0 {
		t.Errorf("restored events = %d, %v", restored, err)
	}
	// A movie root fault is not a TV fault.
	must(os.Remove(filepath.Join(f.config.LibraryDir, placement.RootMarker)))
	if found := f.issues(tvRootHealthCheckID); len(found) != 0 {
		t.Errorf("a movie marker raised %+v", found)
	}
}

func TestTVDownloadCategoryHealth(t *testing.T) {
	f := newTVHealthFixture(t, true)
	check := func(name, movieCode, tvCode string) {
		t.Helper()
		found := f.issues("download_client", tvClientHealthCheckID)
		movie, tv := found["download_client"], found[tvClientHealthCheckID]
		if movie.Code != movieCode || tv.Code != tvCode {
			t.Errorf("%s: movie = %+v, TV = %+v", name, movie, tv)
		}
		if movieCode != "" && movie.Subject != "nzbfast" {
			t.Errorf("%s: movie subject = %q", name, movie.Subject)
		}
		if tvCode != "" && (tv.Subject != tvClientHealthSubject || tv.Args["category"] != nzbfast.TVCategory) {
			t.Errorf("%s: TV issue = %+v", name, tv)
		}
	}
	check("healthy", "", "")
	f.categories(healthMovieCategory)
	check("TV category missing", "", health.CodeTVClientSettings)
	f.categories(healthMovieCategory, strings.Replace(healthTVCategory, `"dir":"bonnyread-tv"`, `"dir":"bonnyread-movies"`, 1))
	check("TV category uses the movie directory", "", health.CodeTVClientSettings)
	f.categories(healthMovieCategory, healthTVCategory)
	check("repaired", "", "")
	f.categories(healthTVCategory)
	check("movie category missing", health.CodeClientSettings, "")
	f.settings.Store(nil)
	check("client down", health.CodeClientUnreachable, health.CodeClientUnreachable)
	f.categories(healthMovieCategory, healthTVCategory)
	check("client back", "", "")
}

func TestTVHealthUnconfigured(t *testing.T) {
	f := newTVHealthFixture(t, false)
	f.categories(healthMovieCategory)
	if found := f.issues("download_client", tvRootHealthCheckID, tvClientHealthCheckID); len(found) != 0 {
		t.Fatalf("unconfigured TV raised %+v", found)
	}
	f.settings.Store(nil)
	found := f.issues("download_client", tvRootHealthCheckID, tvClientHealthCheckID)
	if len(found) != 1 || found["download_client"].Code != health.CodeClientUnreachable {
		t.Fatalf("unconfigured TV with the client down raised %+v", found)
	}
}
