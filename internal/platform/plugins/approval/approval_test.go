package approval

import (
	"archive/zip"
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"math"
	"slices"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/plugins/bundle"
)

func syntheticManifest() bundle.Manifest {
	return bundle.Manifest{
		ID: "synthetic", Version: "1.0.0", ABI: 1, Kind: bundle.Indexer,
		MinHostVersion: "0.1.0", License: "AGPL-3.0-or-later",
		SettingsSchema: jsontext.Value(`{"type":"object"}`),
		Credentials: []bundle.Credential{
			{Name: "api_key", Kind: "api_key"},
			{Name: "alternate_key", Kind: "api_key", ProjectDefault: true},
		},
		Capabilities: &bundle.Capabilities{KV: &bundle.KV{QuotaKB: 128}},
		Hosts:        []string{"api.example.test", "*.mirror.example.test"},
		MemoryMiB:    new(uint32),
		Rate:         &bundle.Rate{RPS: 4, Burst: 8},
		Quotas: []bundle.Quota{
			{Name: "downloads", Per: "day", Limit: new(uint64(200))},
			{Name: "queries", Per: "day", LimitFromSetting: "query_cap", Reset: &bundle.DailyReset{At: "00:00", TZ: "UTC"}},
		},
	}
}

func validated(t *testing.T, m bundle.Manifest) bundle.Manifest {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	archive := zip.NewWriter(&buf)
	for _, file := range []struct {
		name string
		data []byte
	}{
		{"manifest.json", raw},
		{"plugin.wasm", []byte{0, 'a', 's', 'm', 1, 0, 0, 0}},
	} {
		entry, err := archive.Create(file.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(file.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	pkg, err := bundle.Read("synthetic.bnyplug", bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	return pkg.Manifest
}

func approvedFixture(t *testing.T, m bundle.Manifest, settings QuotaSettings) Grant {
	t.Helper()
	grant, err := RecordApproved(validated(t, m), settings)
	if err != nil {
		t.Fatal(err)
	}
	return grant
}

func TestApprovalEvidence(t *testing.T) {
	manifest := validated(t, syntheticManifest())
	settings := QuotaSettings{"query_cap": 50}
	d := Compare(manifest, settings, nil)
	if d.WithinApproval || d.PrivateNetworksWarning || !slices.Equal(d.Changes, []Change{{Reason: InitialApproval}}) {
		t.Fatalf("initial install must require approval: %+v", d)
	}
	d = Compare(manifest, settings, &Grant{})
	if d.WithinApproval || !slices.Contains(d.Changes, Change{MissingEvidence, "approved_grant", ""}) {
		t.Fatalf("zero grant supplied approval evidence: %+v", d)
	}
	for _, candidate := range []struct {
		name     string
		manifest bundle.Manifest
		settings QuotaSettings
		field    string
		item     string
	}{
		{"missing declaration", bundle.Manifest{}, settings, "hosts", ""},
		{"unresolved quota", manifest, nil, "quotas", "queries"},
		{"zero quota evidence", manifest, QuotaSettings{"query_cap": 0}, "quotas", "queries"},
		{"nonfinite rate", func() bundle.Manifest {
			m := syntheticManifest()
			m.Rate.RPS = math.NaN()
			return m
		}(), settings, "rate", ""},
	} {
		t.Run(candidate.name, func(t *testing.T) {
			if _, err := RecordApproved(candidate.manifest, candidate.settings); err == nil {
				t.Fatal("recorded incomplete approval")
			}
			grant := approvedFixture(t, manifest, settings)
			d := Compare(candidate.manifest, candidate.settings, &grant)
			if d.WithinApproval || !slices.Contains(d.Changes, Change{MissingEvidence, candidate.field, candidate.item}) {
				t.Fatalf("incomplete evidence must hold: %+v", d)
			}
		})
	}
}

func TestApprovalExpansions(t *testing.T) {
	settings := QuotaSettings{"query_cap": 50, "other_cap": 50}
	grant := approvedFixture(t, syntheticManifest(), settings)
	for _, tt := range []struct {
		name   string
		update func(*bundle.Manifest)
		want   Change
	}{
		{"plug-in identity", func(m *bundle.Manifest) { m.ID = "another" }, Change{IdentityChanged, "id/kind/abi", ""}},
		{"plug-in kind", func(m *bundle.Manifest) { m.Kind = bundle.AnnounceParser }, Change{IdentityChanged, "id/kind/abi", ""}},
		{"host", func(m *bundle.Manifest) { m.Hosts = append(m.Hosts, "new.example.test") }, Change{HostAdded, "hosts", "new.example.test"}},
		{"host matching a wildcard", func(m *bundle.Manifest) { m.Hosts = []string{"child.mirror.example.test"} }, Change{HostAdded, "hosts", "child.mirror.example.test"}},
		{"wildcard", func(m *bundle.Manifest) { m.Hosts = []string{"*.example.test"} }, Change{HostAdded, "hosts", "*.example.test"}},
		{"archives", func(m *bundle.Manifest) { m.Capabilities.Archives = true }, Change{CapabilityAdded, "capabilities.archives", ""}},
		{"cloudflare", func(m *bundle.Manifest) { m.Capabilities.Cloudflare = true }, Change{CapabilityAdded, "capabilities.cloudflare", ""}},
		{"captcha", func(m *bundle.Manifest) { m.Capabilities.Captcha = true }, Change{CapabilityAdded, "capabilities.captcha", ""}},
		{"memory above default", func(m *bundle.Manifest) { *m.MemoryMiB = 17 }, Change{LimitIncreased, "memory_mib", ""}},
		{"rps", func(m *bundle.Manifest) { m.Rate.RPS += 0.5 }, Change{LimitIncreased, "rate.rps", ""}},
		{"burst", func(m *bundle.Manifest) { m.Rate.Burst++ }, Change{LimitIncreased, "rate.burst", ""}},
		{"KV quota", func(m *bundle.Manifest) { m.Capabilities.KV.QuotaKB++ }, Change{LimitIncreased, "capabilities.kv.quota_kb", ""}},
		{"response above default", func(m *bundle.Manifest) {
			m.Capabilities.HTTP = &bundle.HTTP{MaxResponseBytes: (10 << 20) + 1}
		}, Change{LimitIncreased, "capabilities.http.max_response_bytes", ""}},
		{"added credential", func(m *bundle.Manifest) {
			m.Credentials = append(m.Credentials, bundle.Credential{Name: "second_key", Kind: "api_key"})
		}, Change{CredentialChanged, "credentials", "second_key"}},
		{"credential kind", func(m *bundle.Manifest) { m.Credentials[0].Kind = "secret" }, Change{CredentialChanged, "credentials", "api_key"}},
		{"project credential", func(m *bundle.Manifest) { m.Credentials[0].ProjectDefault = true }, Change{CredentialChanged, "credentials", "api_key"}},
		{"increased fixed quota", func(m *bundle.Manifest) { *m.Quotas[0].Limit++ }, Change{LimitIncreased, "quotas", "downloads"}},
		{"quota removed", func(m *bundle.Manifest) { m.Quotas = m.Quotas[1:] }, Change{QuotaChanged, "quotas", "downloads"}},
		{"quota added", func(m *bundle.Manifest) {
			m.Quotas = append(m.Quotas, bundle.Quota{Name: "pages", Per: "hour", Limit: new(uint64(20))})
		}, Change{QuotaChanged, "quotas", "pages"}},
		{"quota period changed", func(m *bundle.Manifest) { m.Quotas[0].Per = "hour" }, Change{QuotaChanged, "quotas", "downloads"}},
		{"quota reset changed", func(m *bundle.Manifest) { m.Quotas[1].Reset.At = "01:00" }, Change{QuotaChanged, "quotas", "queries"}},
		{"quota reset removed", func(m *bundle.Manifest) { m.Quotas[1].Reset = nil }, Change{QuotaChanged, "quotas", "queries"}},
		{"quota setting changed", func(m *bundle.Manifest) {
			m.Quotas[1].LimitFromSetting = "other_cap"
		}, Change{QuotaChanged, "quotas", "queries"}},
		{"fixed quota replaces setting", func(m *bundle.Manifest) {
			m.Quotas[1].LimitFromSetting = ""
			m.Quotas[1].Limit = new(uint64(50))
		}, Change{QuotaChanged, "quotas", "queries"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := syntheticManifest()
			tt.update(&m)
			d := Compare(validated(t, m), settings, &grant)
			if d.WithinApproval || !slices.Contains(d.Changes, tt.want) {
				t.Fatalf("want change %+v, got %+v", tt.want, d)
			}
		})
	}
}

func TestApprovalWithinGrant(t *testing.T) {
	settings := QuotaSettings{"query_cap": 50}
	initial := syntheticManifest()
	grant := approvedFixture(t, initial, settings)
	for _, update := range []func(*bundle.Manifest){
		func(m *bundle.Manifest) {
			m.Version = "2.0.0"
			slices.Reverse(m.Hosts)
			slices.Reverse(m.Credentials)
			slices.Reverse(m.Quotas)
			*m.MemoryMiB = 16
			m.Capabilities.HTTP = &bundle.HTTP{Hosts: slices.Clone(m.Hosts), MaxResponseBytes: 10 << 20}
		},
		func(m *bundle.Manifest) {
			m.Hosts = m.Hosts[:1]
			m.Credentials = m.Credentials[1:]
			m.Credentials[0].ProjectDefault = false
			*m.MemoryMiB = 8
			m.Rate.RPS = 1
			m.Rate.Burst = 2
			m.Capabilities.KV = nil
			*m.Quotas[0].Limit = 100
		},
	} {
		candidate := syntheticManifest()
		update(&candidate)
		d := Compare(validated(t, candidate), QuotaSettings{"query_cap": 40}, &grant)
		if !d.WithinApproval || len(d.Changes) > 0 {
			t.Fatalf("nonexpanding request held: %+v", d)
		}
	}
}

func TestPrivateNetworksWarning(t *testing.T) {
	settings := QuotaSettings{"query_cap": 50}
	noHTTP := syntheticManifest()
	noHTTP.Hosts = []string{}
	grant := approvedFixture(t, noHTTP, settings)
	expanded := syntheticManifest()
	expanded.Capabilities.HTTP = &bundle.HTTP{PrivateNetworks: true}
	candidate := validated(t, expanded)
	for _, prior := range []*Grant{nil, &grant} {
		d := Compare(candidate, settings, prior)
		if d.WithinApproval || !d.PrivateNetworksWarning {
			t.Fatalf("private networks must warn and hold: %+v", d)
		}
		if prior != nil {
			for _, field := range []string{"capabilities.http", "capabilities.http.private_networks"} {
				if !slices.Contains(d.Changes, Change{CapabilityAdded, field, ""}) {
					t.Fatalf("new HTTP capability omitted: %+v", d)
				}
			}
		}
	}
	expandedGrant := approvedFixture(t, expanded, settings)
	if d := Compare(candidate, settings, &expandedGrant); !d.WithinApproval || !d.PrivateNetworksWarning {
		t.Fatalf("approved private network request must still warn: %+v", d)
	}
	if d := Compare(validated(t, syntheticManifest()), settings, &expandedGrant); !d.WithinApproval || d.PrivateNetworksWarning {
		t.Fatalf("removing private network access must not warn or hold: %+v", d)
	}
}

func TestApprovalSnapshotAgainstMutation(t *testing.T) {
	settings := QuotaSettings{"query_cap": 50}
	m := validated(t, syntheticManifest())
	grant, err := RecordApproved(m, settings)
	if err != nil {
		t.Fatal(err)
	}
	m.Hosts[0] = "expanded.example.test"
	m.Credentials[0].ProjectDefault = true
	m.Capabilities.KV.QuotaKB++
	*m.MemoryMiB = 32
	m.Rate.Burst++
	*m.Quotas[0].Limit++
	m.Quotas[1].Reset.At = "01:00"
	settings["query_cap"] = 60

	d := Compare(validated(t, m), settings, &grant)
	if d.WithinApproval || len(d.Changes) != 7 {
		t.Fatalf("manifest mutation changed the prior grant: %+v", d)
	}
	original := validated(t, syntheticManifest())
	if d := Compare(original, QuotaSettings{"query_cap": 50}, &grant); !d.WithinApproval {
		t.Fatalf("comparison changed the prior grant: %+v", d)
	}
	d = Compare(original, settings, &grant)
	if d.WithinApproval || !slices.Equal(d.Changes, []Change{{LimitIncreased, "quotas", "queries"}}) {
		t.Fatalf("higher setting-backed limit must hold: %+v", d)
	}
}

func TestSubtitleApproval(t *testing.T) {
	settings := QuotaSettings{"query_cap": 50}
	m := syntheticManifest()
	m.Kind = bundle.SubtitleProvider
	m.Media = []string{"movie"}
	m.Languages = jsontext.Value(`"any"`)
	m.Flags = &bundle.SubtitleFlags{AITranslatedOptIn: new(true), MachineTranslatedOptIn: new(false)}
	m.Throttle = map[string]jsontext.Value{"downloads": jsontext.Value(`{"reset":{"at":"00:00","tz":"UTC"}}`)}
	m.Capabilities.Hashes = []string{"synthetic_hash"}
	m.Capabilities.Claims = []string{"synthetic_claim"}
	grant := approvedFixture(t, m, settings)
	m.Throttle["downloads"] = jsontext.Value(`{ "reset": { "tz": "UTC", "at": "00:00" } }`)
	if d := Compare(validated(t, m), settings, &grant); !d.WithinApproval {
		t.Fatalf("equivalent throttle JSON held: %+v", d)
	}
	m.Capabilities.Hashes = append(m.Capabilities.Hashes, "second_hash")
	m.Capabilities.Claims = append(m.Capabilities.Claims, "second_claim")
	m.Capabilities.HIVerifiable = new(true)
	m.Capabilities.ForcedVerifiable = new(true)
	m.Capabilities.HashVerifiable = new(true)
	*m.Flags.AITranslatedOptIn = false
	delete(m.Throttle, "downloads")
	m.Throttle["too_many_requests"] = jsontext.Value(`"1m"`)
	d := Compare(validated(t, m), settings, &grant)
	want := []Change{
		{CapabilityAdded, "capabilities.claims", "second_claim"},
		{CapabilityAdded, "capabilities.forced_verifiable", ""},
		{CapabilityAdded, "capabilities.hash_verifiable", ""},
		{CapabilityAdded, "capabilities.hashes", "second_hash"},
		{CapabilityAdded, "capabilities.hi_verifiable", ""},
		{SubtitleChanged, "flags", ""},
		{SubtitleChanged, "throttle", "downloads"},
		{SubtitleChanged, "throttle", "too_many_requests"},
	}
	if d.WithinApproval || !slices.Equal(d.Changes, want) {
		t.Fatalf("unexpected subtitle changes: %+v", d)
	}
}
