package repo

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadpolicy"
)

// The download policy migration seeds exactly the DLD-059 defaults that
// internal/domain/downloads/policy declares, and one denylist file-content policy
// per kind, on both dialects.
func TestDownloadPolicyMigrationSeedsDefaults(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg store.DatabaseConfig) {
		ctx := t.Context()
		s, err := store.OpenConfigured(ctx, t.TempDir(), cfg, store.BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		rows, err := s.Catalog.DownloadPolicy.Query().Order(downloadpolicy.ByPosition()).All(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defaults := policy.Defaults()
		if len(rows) != len(defaults) {
			t.Fatalf("seeded %d policies, want %d", len(rows), len(defaults))
		}
		for i, want := range defaults {
			row := rows[i]
			got := policy.Policy{ID: row.ID, Name: row.Name, Enabled: row.Enabled, Priority: row.Priority,
				Condition: policy.Condition(row.Condition), AfterSeconds: row.AfterSeconds, Action: policy.Action(row.Action), Simulate: row.Simulate}
			for _, part := range []struct {
				raw  json.RawMessage
				into any
			}{{row.Scope, &got.Scope}, {row.Params, &got.Params}, {row.ActionParams, &got.ActionParams}} {
				if len(part.raw) > 0 && string(part.raw) != "null" {
					if err := json.Unmarshal(part.raw, part.into); err != nil {
						t.Fatalf("%s: %v", row.ID, err)
					}
				}
			}
			if got.Scope.Privacy == "" && want.Scope.Privacy == policy.PrivacyAny {
				got.Scope.Privacy = policy.PrivacyAny
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("seeded policy %d:\n got %+v\nwant %+v", i, got, want)
			}
		}
		settings, err := s.Catalog.DownloadPolicySettings.Get(ctx, "global")
		if err != nil || settings.Simulate {
			t.Fatalf("global settings = %+v, %v", settings, err)
		}
		for _, kind := range []string{"movie", "tv"} {
			content, err := s.Catalog.FileContentPolicy.Get(ctx, kind)
			if err != nil {
				t.Fatal(err)
			}
			if string(content.Mode) != "denylist" || !reflect.DeepEqual(content.Rules, policy.DefaultContentRules) {
				t.Errorf("%s content policy = %+v", kind, content)
			}
			if _, err := policy.Compile(content.Rules); err != nil {
				t.Errorf("%s rules do not compile: %v", kind, err)
			}
		}
	})
}
