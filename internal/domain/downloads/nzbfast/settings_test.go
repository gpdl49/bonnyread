package nzbfast

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestVerifyForCategory(t *testing.T) {
	const (
		downloadRoot = "/fixture/downloads"
		movie        = `"bonnyread-movies":{"dir":"bonnyread-movies","nzb_name":false,"script":"None"}`
		tv           = `"bonnyread-tv":{"dir":"bonnyread-tv","nzb_name":false,"script":"None"}`
	)
	for _, test := range []struct {
		name, categories, autoRename, movieError, tvError string
		version, warning                                  string
		blocksBeforeSettings                              bool
	}{
		{name: "both healthy", categories: movie + "," + tv, autoRename: "false"},
		{name: "movies only", categories: movie, autoRename: "false", tvError: "NZBFast settings drift: cat_meta.bonnyread-tv"},
		{name: "TV only", categories: tv, autoRename: "false", movieError: "NZBFast settings drift: cat_meta.bonnyread-movies"},
		{
			name: "TV uses wrong directory", autoRename: "false",
			categories: movie + `,"bonnyread-tv":{"dir":"bonnyread-movies","nzb_name":false,"script":"None"}`,
			tvError:    "NZBFast settings drift: cat_meta.bonnyread-tv",
		},
		{
			name: "movies run a script", autoRename: "false",
			categories: tv + `,"bonnyread-movies":{"dir":"bonnyread-movies","nzb_name":false,"script":"fixture-script"}`,
			movieError: "NZBFast settings drift: cat_meta.bonnyread-movies",
		},
		{
			name: "malformed movie entry", autoRename: "false",
			categories: tv + `,"bonnyread-movies":{"nzb_name":"false"}`,
			movieError: "invalid NZBFast category settings: cat_meta.bonnyread-movies",
		},
		{
			name: "global rename drift", categories: movie + "," + tv, autoRename: "true",
			movieError: "NZBFast settings drift: auto_rename", tvError: "NZBFast settings drift: auto_rename",
		},
		{
			name: "newer with safe settings", version: "99999.0.0", categories: movie + "," + tv, autoRename: "false",
			warning: "NZBFast v99999.0.0 is newer than the latest qualified release v" + Version,
		},
		{
			name: "newer with unsafe settings", version: "99999.0.0", categories: movie + "," + tv, autoRename: "true",
			warning:    "NZBFast v99999.0.0 is newer than the latest qualified release v" + Version,
			movieError: "NZBFast settings drift: auto_rename", tvError: "NZBFast settings drift: auto_rename",
		},
		{
			name: "older", version: "0.0.0", blocksBeforeSettings: true,
			movieError: "NZBFast v0.0.0 is outside the qualified releases (v" + qualifiedVersions[len(qualifiedVersions)-1] + " through v" + Version + ")",
			tvError:    "NZBFast v0.0.0 is outside the qualified releases (v" + qualifiedVersions[len(qualifiedVersions)-1] + " through v" + Version + ")",
		},
		{
			name: "unreadable", version: "unexpected", blocksBeforeSettings: true,
			movieError: "unreadable NZBFast version", tvError: "unreadable NZBFast version",
		},
	} {
		releases := qualifiedVersions
		if test.version != "" {
			releases = []string{test.version}
		}
		for _, release := range releases {
			t.Run(test.name+"/v"+release, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Query().Get("mode") {
					case "version":
						fmt.Fprintf(w, `{"nzbfast":%q}`, release)
					case "get_config":
						if test.blocksBeforeSettings {
							t.Error("requested settings after refusing the version")
						}
						_, _ = w.Write([]byte(`{"config":{"nzbfast":{
						"out_dir":"` + downloadRoot + `","auto_rename":` + test.autoRename + `,
						"rename_junk":false,"rename_media_only":false,"rename_from_nzb":false,
						"early_file_publish":false,"write_through":false,"heal_auto":false,
						"refeed_nzb":false,"alt_auto_search":false,"alt_auto_switch":false,
						"identity_lookup":false,"index_enabled":false,"spot_enabled":false,
						"watchlist_external":false,"smart_folders":[],"library_cats":[],
						"move_completed":"","move_completed_cats":"","write_through_cats":"",
						"pre_queue_script":"","script":"","dupe_scope":"exact","dupe_action":"pause",
						"history_keep_count":0,"history_keep_secs":0,"cat_meta":{` + test.categories + `}
					}}}`))
					default:
						t.Errorf("unexpected request: %s", r.URL.RequestURI())
						w.WriteHeader(http.StatusBadRequest)
					}
				}))
				defer server.Close()
				client, err := New(server.URL, "fixture-key")
				if err != nil {
					t.Fatal(err)
				}
				ctx := context.Background()
				warning, err := client.CheckVersionCompatibility(ctx)
				if warning != test.warning || (err != nil) != test.blocksBeforeSettings {
					t.Errorf("version compatibility returned warning %q, error %v", warning, err)
				}
				checkVerification(t, MovieCategory, client.Verify(ctx, downloadRoot), test.movieError)
				checkVerification(t, TVCategory, client.VerifyForCategory(ctx, TVCategory, downloadRoot), test.tvError)
			})
		}
	}
}

func checkVerification(t *testing.T, category string, err error, want string) {
	t.Helper()
	if want == "" && err == nil {
		return
	}
	if err == nil || err.Error() != want {
		t.Errorf("verify %s returned %v, want %q", category, err, want)
	}
}
