package app

import (
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func TestDownloadPoliciesRoundTripAndValidate(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		config := indexerTestConfig(t)
		config.Database = db
		app := openTestApp(t, config)
		ctx := t.Context()
		current, err := app.GetDownloadPolicies(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(current.Items) != len(policy.Defaults()) || current.Simulate {
			t.Fatalf("fresh install policies = %d, simulate %v", len(current.Items), current.Simulate)
		}
		// Every default survives the API round trip unchanged.
		for i, want := range policy.Defaults() {
			got := policyFromGen(current.Items[i])
			if got.ID != want.ID || got.AfterSeconds != want.AfterSeconds || got.Action != want.Action ||
				got.Params != want.Params || got.ActionParams != want.ActionParams {
				t.Errorf("default %s round-tripped as %+v", want.ID, got)
			}
		}
		lo, hi := 50.0, 10.0
		for name, item := range map[string]gen.DownloadPolicy{
			"relabel without label": {Id: "a", Name: "a", Condition: gen.DownloadPolicyConditionNoSeeders, AfterSeconds: 60, Action: gen.DownloadPolicyActionRelabel},
			"inverted band": {Id: "b", Name: "b", Condition: gen.DownloadPolicyConditionNoProgress, AfterSeconds: 60, Action: gen.DownloadPolicyActionNotify,
				Scope: &gen.DownloadPolicyScope{CompletionMin: &lo, CompletionMax: &hi}},
			"instant clock":      {Id: "c", Name: "c", Condition: gen.DownloadPolicyConditionNoProgress, AfterSeconds: 0, Action: gen.DownloadPolicyActionNotify},
			"slow without speed": {Id: "d", Name: "d", Enabled: true, Condition: gen.DownloadPolicyConditionSlowSpeed, AfterSeconds: 60, Action: gen.DownloadPolicyActionNotify},
		} {
			if _, err := app.ReplaceDownloadPolicies(ctx, gen.DownloadPolicies{Items: []gen.DownloadPolicy{item}}); err == nil {
				t.Errorf("%s: accepted", name)
			}
		}
		duplicate := current.Items[0]
		if _, err := app.ReplaceDownloadPolicies(ctx, gen.DownloadPolicies{Items: []gen.DownloadPolicy{duplicate, duplicate}}); err == nil {
			t.Error("duplicate ids accepted")
		}
		mine := gen.DownloadPolicy{Id: "usenet-slow", Name: "Slow Usenet", Enabled: true, Priority: 5,
			Condition: gen.DownloadPolicyConditionSlowSpeed, AfterSeconds: 900, Action: gen.DownloadPolicyActionStop, Simulate: true,
			Scope:  &gen.DownloadPolicyScope{Protocols: &[]gen.DownloadPolicyScopeProtocols{gen.DownloadPolicyScopeProtocolsUsenet}},
			Params: &gen.DownloadPolicyParams{MinSpeed: valuePtr(int64(1 << 20)), WindowSeconds: valuePtr(int64(300))}}
		saved, err := app.ReplaceDownloadPolicies(ctx, gen.DownloadPolicies{Simulate: true, Items: append(current.Items[:2], mine)})
		if err != nil {
			t.Fatal(err)
		}
		if !saved.Simulate || len(saved.Items) != 3 || saved.Items[2].Id != "usenet-slow" || !saved.Items[2].Simulate ||
			valueOf(saved.Items[2].Params.MinSpeed) != 1<<20 {
			t.Fatalf("saved = %+v", saved)
		}
		policies, simulate, err := downloads.LoadPolicies(ctx, app.store.Catalog)
		if err != nil || !simulate || len(policies) != 3 || policies[2].Scope.Protocols[0] != "usenet" {
			t.Fatalf("loaded = %+v, %v, %v", policies, simulate, err)
		}
	})
}

func TestFileContentPoliciesRoundTripAndValidate(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		config := indexerTestConfig(t)
		config.Database = db
		app := openTestApp(t, config)
		ctx := t.Context()
		current, err := app.GetFileContentPolicies(ctx)
		if err != nil || len(current.Items) != 2 {
			t.Fatalf("content policies = %+v, %v", current, err)
		}
		if _, err := app.ReplaceFileContentPolicies(ctx, gen.FileContentPolicies{Items: []gen.FileContentPolicy{
			{MediaKind: gen.ContentKindMovie, Mode: gen.ContentDenylist, Rules: []string{"regex:("}, OnBlocked: gen.ContentSkipFiles},
		}}); err == nil {
			t.Fatal("invalid regex accepted")
		}
		saved, err := app.ReplaceFileContentPolicies(ctx, gen.FileContentPolicies{Items: []gen.FileContentPolicy{
			{MediaKind: gen.ContentKindTV, Mode: gen.ContentAllowlist, Rules: []string{"*.mkv", "*.srt"}, OnBlocked: gen.ContentFailIfAny},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if tv := saved.Items[1]; tv.MediaKind != gen.ContentKindTV || tv.Mode != gen.ContentAllowlist || len(tv.Rules) != 2 || tv.OnBlocked != gen.ContentFailIfAny {
			t.Fatalf("tv = %+v", tv)
		}
		loaded, err := downloads.LoadContentPolicy(ctx, app.store.Catalog, "tv")
		if err != nil || loaded.Mode != policy.Allowlist || loaded.OnBlocked != policy.FailIfAny {
			t.Fatalf("loaded = %+v, %v", loaded, err)
		}
	})
}
