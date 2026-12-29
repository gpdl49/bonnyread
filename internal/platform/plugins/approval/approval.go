// Package approval compares the requests of validated plug-in manifests with
// explicit administrative approvals (PLT-146). The caller must select the
// approval for the same installation and perform package trust checks
// separately. The approved envelope describes requested rights before any
// runtime cap or enforcement policy is applied.
//
// Hosts are exact declarations, including wildcard patterns. A top-level host
// list enables ordinary HTTP; the HTTP block can request additional rights.
// Omitted HTTP response limits and zero memory requests use the documented
// platform defaults. Quota additions, removals, and changes of period, reset,
// or setting reference require approval because their effect cannot be
// compared as a numeric ceiling. Changes to subtitle opt-ins and throttle
// overrides also require review because their policy effects may differ.
// Credential comparisons concern declarations; the caller supplies any
// secrets through its separate credential handling.
package approval

import (
	"cmp"
	"errors"
	"math"
	"slices"

	"github.com/gpdl49/bonnyread/internal/platform/plugins/bundle"
)

// QuotaSettings contains positive, effective values for limit_from_setting
// keys. The caller supplies these from the trusted configuration at the time
// of approval or evaluation, including any applied defaults. An absent key
// leaves the quota unresolved.
type QuotaSettings map[string]uint64

// Grant is an immutable snapshot of the permission envelope the administrator
// explicitly approved. Its zero value provides no approval evidence.
type Grant struct {
	rights *rights
}

type Reason string

const (
	InitialApproval   Reason = "initial_approval"
	MissingEvidence   Reason = "missing_evidence"
	IdentityChanged   Reason = "identity_changed"
	HostAdded         Reason = "host_added"
	CapabilityAdded   Reason = "capability_added"
	LimitIncreased    Reason = "limit_increased"
	CredentialChanged Reason = "credential_changed"
	QuotaChanged      Reason = "quota_changed"
	SubtitleChanged   Reason = "subtitle_policy_changed"
)

// Change describes the request or approval evidence that requires review.
// Name identifies the affected host, credential, quota, or capability member
// when the field contains several declarations.
type Change struct {
	Reason Reason
	Field  string
	Name   string
}

// Decision tells the caller whether an upgrade fits within its existing grant.
// A false WithinApproval means hold the candidate and keep the existing grant.
// PrivateNetworksWarning applies whenever private networks are requested,
// including when that request already fits within the grant.
type Decision struct {
	WithinApproval         bool
	PrivateNetworksWarning bool
	Changes                []Change
}

// RecordApproved snapshots the authorized rights from a validated manifest.
// The caller must obtain explicit administrative approval before calling it.
// A request with unresolved limits cannot become an approval snapshot.
func RecordApproved(manifest bundle.Manifest, settings QuotaSettings) (Grant, error) {
	snapshot, missing := collect(manifest, settings)
	if len(missing) != 0 {
		return Grant{}, errors.New("incomplete approval evidence")
	}
	return Grant{rights: &snapshot}, nil
}

// Compare evaluates a validated candidate manifest. A nil approved grant
// requires initial approval. The caller must keep its previous grant and
// version while a new approval is pending.
func Compare(manifest bundle.Manifest, settings QuotaSettings, approved *Grant) Decision {
	candidate, missing := collect(manifest, settings)
	decision := Decision{
		PrivateNetworksWarning: manifest.Capabilities != nil &&
			manifest.Capabilities.HTTP != nil && manifest.Capabilities.HTTP.PrivateNetworks,
		Changes: missing,
	}
	switch {
	case approved == nil:
		decision.add(InitialApproval, "", "")
	case approved.rights == nil:
		decision.add(MissingEvidence, "approved_grant", "")
	case len(missing) != 0:
		// A partial projection is insufficient for an upgrade comparison.
	case approved.rights.identity != candidate.identity:
		decision.add(IdentityChanged, "id/kind/abi", "")
	default:
		decision.compare(*approved.rights, candidate)
	}
	slices.SortFunc(decision.Changes, func(a, b Change) int {
		return cmp.Or(cmp.Compare(a.Field, b.Field), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Reason, b.Reason))
	})
	decision.WithinApproval = len(decision.Changes) == 0
	return decision
}

type identity struct {
	id   string
	kind bundle.Kind
	abi  uint32
}

type capability struct {
	field string
	name  string
}

type quota struct {
	period  string
	setting string
	limit   uint64
	reset   bundle.DailyReset
}

type rights struct {
	identity     identity
	hosts        map[string]struct{}
	capabilities map[capability]struct{}
	credentials  map[string]bundle.Credential
	quotas       map[string]quota
	throttle     map[string]string
	subtitle     subtitleFlags
	memoryMiB    uint32
	response     uint32
	kvQuotaKB    uint32
	rate         bundle.Rate
}

type subtitleFlags struct {
	aiTranslated      bool
	machineTranslated bool
}

// collect projects only approval-relevant fields. Its input contract is the
// validated bundle manifest; the checks here guard against incomplete
// snapshots and unresolved configuration, and avoid treating them as zero.
func collect(m bundle.Manifest, settings QuotaSettings) (rights, []Change) {
	r := rights{
		identity:     identity{id: m.ID, kind: m.Kind, abi: m.ABI},
		hosts:        make(map[string]struct{}, len(m.Hosts)),
		capabilities: make(map[capability]struct{}),
		credentials:  make(map[string]bundle.Credential, len(m.Credentials)),
		quotas:       make(map[string]quota, len(m.Quotas)),
		throttle:     make(map[string]string, len(m.Throttle)),
	}
	var missing []Change
	addMissing := func(field, name string) {
		missing = append(missing, Change{MissingEvidence, field, name})
	}

	if m.ID == "" || m.Kind == "" || m.ABI != 1 {
		addMissing("id/kind/abi", "")
	}
	if m.Hosts == nil {
		addMissing("hosts", "")
	}
	for _, host := range m.Hosts {
		r.hosts[host] = struct{}{}
	}
	if m.Capabilities == nil {
		addMissing("capabilities", "")
	} else {
		r.collectCapabilities(*m.Capabilities)
	}
	if m.MemoryMiB == nil {
		addMissing("memory_mib", "")
	} else {
		r.memoryMiB = *m.MemoryMiB
		if r.memoryMiB == 0 {
			r.memoryMiB = 16 // PLT-149 host default.
		}
	}
	if m.Rate == nil || !(m.Rate.RPS > 0) || math.IsInf(m.Rate.RPS, 1) || m.Rate.Burst == 0 {
		addMissing("rate", "")
	} else {
		r.rate = *m.Rate
	}
	if m.Credentials == nil {
		addMissing("credentials", "")
	}
	for _, credential := range m.Credentials {
		if _, duplicate := r.credentials[credential.Name]; duplicate || credential.Name == "" || credential.Kind == "" {
			addMissing("credentials", credential.Name)
		}
		r.credentials[credential.Name] = credential
	}
	if m.Quotas == nil {
		addMissing("quotas", "")
	}
	for _, declaration := range m.Quotas {
		q := quota{period: declaration.Per, setting: declaration.LimitFromSetting}
		if declaration.Reset != nil {
			q.reset = *declaration.Reset
		}
		switch {
		case declaration.Limit != nil && q.setting == "":
			q.limit = *declaration.Limit
		case declaration.Limit == nil && q.setting != "":
			q.limit = settings[q.setting]
		}
		if _, duplicate := r.quotas[declaration.Name]; duplicate || q.limit == 0 || declaration.Name == "" || q.period == "" {
			addMissing("quotas", declaration.Name)
		}
		r.quotas[declaration.Name] = q
	}
	if m.Kind == bundle.SubtitleProvider {
		if m.Flags == nil || m.Flags.AITranslatedOptIn == nil || m.Flags.MachineTranslatedOptIn == nil {
			addMissing("flags", "")
		} else {
			r.subtitle = subtitleFlags{*m.Flags.AITranslatedOptIn, *m.Flags.MachineTranslatedOptIn}
		}
		if m.Throttle == nil {
			addMissing("throttle", "")
		}
		for code, raw := range m.Throttle {
			value := raw.Clone()
			if err := value.Canonicalize(); err != nil {
				addMissing("throttle", code)
				continue
			}
			r.throttle[code] = string(value)
		}
	}
	return r, missing
}

func (r *rights) collectCapabilities(c bundle.Capabilities) {
	http := c.HTTP != nil || len(r.hosts) != 0
	privateNetworks := c.HTTP != nil && c.HTTP.PrivateNetworks
	for _, cap := range []struct {
		field string
		on    bool
	}{
		{"capabilities.http", http},
		{"capabilities.http.private_networks", privateNetworks},
		{"capabilities.kv", c.KV != nil},
		{"capabilities.archives", c.Archives},
		{"capabilities.cloudflare", c.Cloudflare},
		{"capabilities.captcha", c.Captcha},
		{"capabilities.hi_verifiable", enabled(c.HIVerifiable)},
		{"capabilities.forced_verifiable", enabled(c.ForcedVerifiable)},
		{"capabilities.hash_verifiable", enabled(c.HashVerifiable)},
	} {
		if cap.on {
			r.capabilities[capability{field: cap.field}] = struct{}{}
		}
	}
	for _, hash := range c.Hashes {
		r.capabilities[capability{field: "capabilities.hashes", name: hash}] = struct{}{}
	}
	for _, claim := range c.Claims {
		r.capabilities[capability{field: "capabilities.claims", name: claim}] = struct{}{}
	}
	if http {
		r.response = 10 << 20 // PLT-147 default response cap.
		if c.HTTP != nil && c.HTTP.MaxResponseBytes != 0 {
			r.response = c.HTTP.MaxResponseBytes
		}
	}
	if c.KV != nil {
		r.kvQuotaKB = c.KV.QuotaKB
	}
}

func enabled(flag *bool) bool {
	return flag != nil && *flag
}

func (d *Decision) add(reason Reason, field, name string) {
	d.Changes = append(d.Changes, Change{reason, field, name})
}

func (d *Decision) compare(previous, candidate rights) {
	for host := range candidate.hosts {
		// Approve the declared entry verbatim. Wildcard containment depends
		// on the runtime matcher and is deliberately outside this comparison.
		if _, ok := previous.hosts[host]; !ok {
			d.add(HostAdded, "hosts", host)
		}
	}
	for cap := range candidate.capabilities {
		if _, ok := previous.capabilities[cap]; !ok {
			d.add(CapabilityAdded, cap.field, cap.name)
		}
	}
	for _, limit := range []struct {
		field     string
		increased bool
	}{
		{"memory_mib", candidate.memoryMiB > previous.memoryMiB},
		{"rate.rps", candidate.rate.RPS > previous.rate.RPS},
		{"rate.burst", candidate.rate.Burst > previous.rate.Burst},
		{"capabilities.http.max_response_bytes", candidate.response > previous.response},
		{"capabilities.kv.quota_kb", candidate.kvQuotaKB > previous.kvQuotaKB},
	} {
		if limit.increased {
			d.add(LimitIncreased, limit.field, "")
		}
	}
	for name, requested := range candidate.credentials {
		if granted, ok := previous.credentials[name]; !ok || requested.Kind != granted.Kind ||
			(requested.ProjectDefault && !granted.ProjectDefault) {
			d.add(CredentialChanged, "credentials", name)
		}
	}

	for name, requested := range candidate.quotas {
		granted, ok := previous.quotas[name]
		switch {
		case !ok || requested.period != granted.period || requested.setting != granted.setting || requested.reset != granted.reset:
			d.add(QuotaChanged, "quotas", name)
		case requested.limit > granted.limit:
			d.add(LimitIncreased, "quotas", name)
		}
	}
	for name := range previous.quotas {
		if _, present := candidate.quotas[name]; !present {
			d.add(QuotaChanged, "quotas", name)
		}
	}
	if candidate.subtitle != previous.subtitle {
		d.add(SubtitleChanged, "flags", "")
	}
	for code, value := range candidate.throttle {
		if previous.throttle[code] != value {
			d.add(SubtitleChanged, "throttle", code)
		}
	}
	for code := range previous.throttle {
		if _, present := candidate.throttle[code]; !present {
			d.add(SubtitleChanged, "throttle", code)
		}
	}
}
