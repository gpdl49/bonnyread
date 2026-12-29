package registry

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/plugins"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/approval"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/plugintest"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/trust"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

// eachDialect runs a test on SQLite and, when configured, PostgreSQL.
func eachDialect(t *testing.T, run func(t *testing.T, s *store.Store)) {
	t.Run("sqlite", func(t *testing.T) {
		s, err := store.Open(t.Context(), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		run(t, s)
	})
	t.Run("postgres", func(t *testing.T) {
		s, err := store.OpenConfigured(t.Context(), t.TempDir(), store.PostgreSQL(storetest.PostgresDSN(t)), store.BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		run(t, s)
	})
}

func events(t *testing.T, s *store.Store) []string {
	t.Helper()
	var out []string
	err := s.Transact(t.Context(), func(tx *store.Tx) error {
		rows, err := tx.Catalog.Event.Query().All(t.Context())
		for _, row := range rows {
			if row.Type == EventDisabled {
				var source struct {
					Data struct{ Reason, Version string }
				}
				_ = json.Unmarshal(row.Data, &source)
				out = append(out, row.Type+":"+source.Data.Reason+":"+source.Data.Version)
			} else if row.Topic == EventTopic {
				var e ChangedEvent
				_ = json.Unmarshal(row.Data, &e)
				out = append(out, row.Type+":"+e.Action+":"+e.Version)
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestInstallApproveUpgrade(t *testing.T) {
	eachDialect(t, func(t *testing.T, s *store.Store) {
		ctx := t.Context()
		r := &Registry{Store: s, Policy: trust.AllowSigned}
		signer := plugintest.NewSigner(t)
		if _, err := r.AddTrustKey(ctx, "author", signer.PublicKey(), "admin"); err != nil {
			t.Fatal(err)
		}
		if _, err := r.AddTrustKey(ctx, "again", signer.PublicKey(), "admin"); !errors.Is(err, ErrTrustKey) {
			t.Fatalf("duplicate trust key: %v", err)
		}
		install := func(version string, overrides map[string]string, signed bool) (InstallResult, error) {
			var sig *plugintest.Signer
			if signed {
				sig = &signer
			}
			data := plugintest.Package(t, plugintest.Manifest("example.subs", version, overrides), plugintest.MinimalWASM, sig)
			return r.Install(ctx, InstallRequest{Name: "p.bnyplug", Data: data, Actor: "admin"})
		}

		if _, err := install("1.0.0", nil, false); !errors.Is(err, trust.ErrUnsigned) {
			t.Fatalf("unsigned install under signed: %v", err)
		}
		first, err := install("1.0.0", nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if !first.Held || first.Plugin.Enabled || first.Plugin.Pending == nil ||
			first.Plugin.Pending.Changes[0].Reason != approval.InitialApproval || first.Plugin.SignerKeyID == "" {
			t.Fatalf("first install should be held for approval: %+v", first)
		}
		if _, err := install("1.0.0", nil, true); !errors.Is(err, ErrDuplicate) {
			t.Fatalf("duplicate version: %v", err)
		}
		if _, err := r.SetEnabled(ctx, first.Plugin.ID, true, ""); !errors.Is(err, ErrNotApproved) {
			t.Fatalf("enable before approval: %v", err)
		}
		approved, err := r.Approve(ctx, first.Plugin.ID, "admin", nil)
		if err != nil || !approved.Enabled || approved.Granted == nil || approved.Pending != nil {
			t.Fatalf("approve: %+v %v", approved, err)
		}

		// Same grants: replaces 1.0.0 at once.
		second, err := install("1.1.0", nil, true)
		if err != nil || second.Held || second.Replaced != "1.0.0" || !second.Plugin.Enabled {
			t.Fatalf("in-grant upgrade: %+v %v", second, err)
		}
		// A new host: held while 1.1.0 keeps running (F5).
		third, err := install("1.2.0", map[string]string{"hosts": `["api.example.test","dl.example.test"]`}, true)
		if err != nil || !third.Held || third.Plugin.Enabled {
			t.Fatalf("upgrade with new host: %+v %v", third, err)
		}
		if c := third.Plugin.Pending.Changes; len(c) != 1 || c[0].Reason != approval.HostAdded || c[0].Name != "dl.example.test" {
			t.Fatalf("pending changes %+v", c)
		}
		enabled, err := r.Enabled(ctx)
		if err != nil || len(enabled) != 1 || enabled[0].Version != "1.1.0" || len(enabled[0].WASM) == 0 {
			t.Fatalf("enabled during hold: %+v %v", enabled, err)
		}
		if _, err := r.Approve(ctx, third.Plugin.ID, "admin", nil); err != nil {
			t.Fatal(err)
		}
		enabled, _ = r.Enabled(ctx)
		if len(enabled) != 1 || enabled[0].Version != "1.2.0" {
			t.Fatalf("after approval: %+v", enabled)
		}

		// Auto-disable publishes plugin.disabled.
		disabled, err := r.SetEnabled(ctx, third.Plugin.ID, false, DisabledAuto)
		if err != nil || disabled.Enabled || disabled.DisabledReason != DisabledAuto || disabled.DisabledAt == nil {
			t.Fatalf("auto-disable: %+v %v", disabled, err)
		}
		reenabled, err := r.SetEnabled(ctx, third.Plugin.ID, true, "")
		if err != nil || !reenabled.Enabled || reenabled.DisabledReason != "" {
			t.Fatalf("re-enable: %+v %v", reenabled, err)
		}
		want := []string{
			"plugin.changed:installed:1.0.0", "plugin.changed:enabled:1.0.0", "plugin.changed:upgraded:1.1.0",
			"plugin.changed:installed:1.2.0", "plugin.changed:upgraded:1.2.0", "plugin.changed:disabled:1.2.0",
			"plugin.disabled:auto:1.2.0", "plugin.changed:enabled:1.2.0",
		}
		if got := events(t, s); len(got) != len(want) {
			t.Fatalf("events\n got %v\nwant %v", got, want)
		} else {
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("events\n got %v\nwant %v", got, want)
				}
			}
		}

		// Deleting the trust key keeps the plug-in, signer cleared.
		keys, _ := r.ListTrustKeys(ctx)
		if err := r.DeleteTrustKey(ctx, keys[0].ID); err != nil {
			t.Fatal(err)
		}
		got, err := r.Get(ctx, third.Plugin.ID)
		if err != nil || got.SignerKeyID != "" || !got.Enabled {
			t.Fatalf("after key delete: %+v %v", got, err)
		}
		if err := r.Delete(ctx, first.Plugin.ID); err != nil {
			t.Fatal(err)
		}
		list, _ := r.List(ctx)
		if len(list) != 2 {
			t.Fatalf("list after delete: %d", len(list))
		}
	})
}

func TestInstallPolicy(t *testing.T) {
	eachDialect(t, func(t *testing.T, s *store.Store) {
		ctx := t.Context()
		data := plugintest.Package(t, plugintest.Manifest("example.any", "1.0.0", nil), plugintest.MinimalWASM, nil)
		none := &Registry{Store: s, Policy: trust.AllowNone}
		if _, err := none.Install(ctx, InstallRequest{Name: "p.bnyplug", Data: data, AllowUnsigned: true}); !errors.Is(err, trust.ErrPolicyNone) {
			t.Fatalf("none: %v", err)
		}
		anyPolicy := &Registry{Store: s, Policy: trust.AllowAny}
		if _, err := anyPolicy.Install(ctx, InstallRequest{Name: "p.bnyplug", Data: data}); !errors.Is(err, trust.ErrUnsignedNeeds) {
			t.Fatalf("any without toggle: %v", err)
		}
		res, err := anyPolicy.Install(ctx, InstallRequest{Name: "p.bnyplug", Data: data, AllowUnsigned: true})
		if err != nil || !res.Held || !res.Plugin.Pending.Unverified || res.Plugin.Signed {
			t.Fatalf("any with toggle: %+v %v", res, err)
		}
		approved, err := anyPolicy.Approve(ctx, res.Plugin.ID, "admin", nil)
		if err != nil || !approved.Granted.Unverified {
			t.Fatalf("unverified approval: %+v %v", approved, err)
		}
		// An unverified install never auto-upgrades.
		next := plugintest.Package(t, plugintest.Manifest("example.any", "1.0.1", nil), plugintest.MinimalWASM, nil)
		res, err = anyPolicy.Install(ctx, InstallRequest{Name: "p.bnyplug", Data: next, AllowUnsigned: true})
		if err != nil || !res.Held {
			t.Fatalf("unverified upgrade must be held: %+v %v", res, err)
		}
		// Quota settings must be supplied for limit_from_setting.
		quota := plugintest.Package(t, plugintest.Manifest("example.quota", "1.0.0", map[string]string{
			"settings_schema": `{"type":"object","properties":{"daily":{"type":"integer"}}}`,
			"quotas":          `[{"name":"downloads","per":"day","limit_from_setting":"daily"}]`,
		}), plugintest.MinimalWASM, nil)
		res, err = anyPolicy.Install(ctx, InstallRequest{Name: "p.bnyplug", Data: quota, AllowUnsigned: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := anyPolicy.Approve(ctx, res.Plugin.ID, "admin", nil); !errors.Is(err, ErrApprovalInput) {
			t.Fatalf("approval without quota setting: %v", err)
		}
		if _, err := anyPolicy.Approve(ctx, res.Plugin.ID, "admin", approval.QuotaSettings{"daily": 20}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestKV(t *testing.T) {
	eachDialect(t, func(t *testing.T, s *store.Store) {
		ctx := t.Context()
		now := time.Unix(1_800_000_000, 0)
		kv := &KV{Store: s, OwnerType: "subtitle_provider", OwnerID: "1", Now: func() time.Time { return now }}
		other := &KV{Store: s, OwnerType: "subtitle_provider", OwnerID: "2", Now: kv.Now}
		if err := kv.Put(ctx, "a", []byte("12345"), time.Time{}, 16); err != nil {
			t.Fatal(err)
		}
		if err := kv.Put(ctx, "a", []byte("123456789"), time.Time{}, 16); err != nil {
			t.Fatalf("overwrite within quota: %v", err)
		}
		if err := kv.Put(ctx, "b", []byte("1234567"), time.Time{}, 16); !errors.Is(err, plugins.ErrKVQuota) {
			t.Fatalf("quota: %v", err)
		}
		if err := kv.Put(ctx, "bonny:cookies", make([]byte, 100), time.Time{}, 0); err != nil {
			t.Fatal(err)
		}
		if err := kv.Put(ctx, "b", []byte("1"), now.Add(time.Minute), 16); err != nil {
			t.Fatalf("reserved keys are not charged: %v", err)
		}
		if v, ok, err := kv.Get(ctx, "a"); err != nil || !ok || string(v) != "123456789" {
			t.Fatalf("get: %q %v %v", v, ok, err)
		}
		if _, ok, _ := other.Get(ctx, "a"); ok {
			t.Fatal("owners are not isolated")
		}
		now = now.Add(2 * time.Minute)
		if _, ok, _ := kv.Get(ctx, "b"); ok {
			t.Fatal("expired key returned")
		}
		if err := kv.Delete(ctx, "a"); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := kv.Get(ctx, "a"); ok {
			t.Fatal("deleted key returned")
		}
		if err := DeleteOwner(ctx, s, "subtitle_provider", "1"); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := kv.Get(ctx, "bonny:cookies"); ok {
			t.Fatal("owner delete left keys")
		}
	})
}
