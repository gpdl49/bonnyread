package bundle

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"golang.org/x/text/language"
)

// Kind identifies the extension point declared by an ABI v1 package.
type Kind string

const (
	SubtitleProvider   Kind = "subtitle_provider"
	Indexer            Kind = "indexer"
	DDLHost            Kind = "ddl_host"
	NotificationTarget Kind = "notification_target"
	AnnounceParser     Kind = "announce_parser"
)

// Manifest is the ABI v1 package declaration. All capabilities and limits
// describe requests. MemoryMiB zero requests the host default (PLT-149).
type Manifest struct {
	ID             string                    `json:"id"`
	Version        string                    `json:"version"`
	ABI            uint32                    `json:"abi"`
	Kind           Kind                      `json:"kind"`
	MinHostVersion string                    `json:"min_host_version"`
	License        string                    `json:"license"`
	SettingsSchema jsontext.Value            `json:"settings_schema"`
	Credentials    []Credential              `json:"credentials"`
	Capabilities   *Capabilities             `json:"capabilities"`
	Hosts          []string                  `json:"hosts"`
	MemoryMiB      *uint32                   `json:"memory_mib"`
	Rate           *Rate                     `json:"rate"`
	Quotas         []Quota                   `json:"quotas"`
	Media          []string                  `json:"media,omitzero"`
	Languages      jsontext.Value            `json:"languages,omitzero"`
	Throttle       map[string]jsontext.Value `json:"throttle,omitzero"`
	Flags          *SubtitleFlags            `json:"flags,omitzero"`
}

type Credential struct {
	Name           string `json:"name"`
	Kind           string `json:"kind"`
	ProjectDefault bool   `json:"project_default,omitzero"`
}

type Capabilities struct {
	HTTP             *HTTP    `json:"http,omitzero"`
	KV               *KV      `json:"kv,omitzero"`
	Archives         bool     `json:"archives,omitzero"`
	Cloudflare       bool     `json:"cloudflare,omitzero"`
	Captcha          bool     `json:"captcha,omitzero"`
	Hashes           []string `json:"hashes,omitzero"`
	Claims           []string `json:"claims,omitzero"`
	HIVerifiable     *bool    `json:"hi_verifiable,omitzero"`
	ForcedVerifiable *bool    `json:"forced_verifiable,omitzero"`
	HashVerifiable   *bool    `json:"hash_verifiable,omitzero"`
}

type HTTP struct {
	Hosts            []string `json:"hosts,omitzero"`
	PrivateNetworks  bool     `json:"private_networks,omitzero"`
	MaxResponseBytes uint32   `json:"max_response_bytes,omitzero"`
}

type KV struct {
	QuotaKB uint32 `json:"quota_kb"`
}

type Rate struct {
	RPS   float64 `json:"rps"`
	Burst uint32  `json:"burst"`
}

type Quota struct {
	Name             string      `json:"name"`
	Per              string      `json:"per"`
	Limit            *uint64     `json:"limit,omitzero"`
	LimitFromSetting string      `json:"limit_from_setting,omitzero"`
	Reset            *DailyReset `json:"reset,omitzero"`
}

type DailyReset struct {
	At string `json:"at"`
	TZ string `json:"tz"`
}

type SubtitleFlags struct {
	AITranslatedOptIn      *bool `json:"ai_translated_opt_in"`
	MachineTranslatedOptIn *bool `json:"machine_translated_opt_in"`
}

var (
	identifier = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,127}$`)
	dnsLabel   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	semver     = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-((?:0|[1-9][0-9]*|[0-9]*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9][0-9]*|[0-9]*[a-zA-Z-][0-9a-zA-Z-]*))*))?(?:\+[0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*)?$`)
)

func parseManifest(data []byte) (Manifest, error) {
	var m Manifest
	// Go's v2 decoder rejects duplicate names, invalid UTF-8 and case
	// variants of declared fields. Bound JSON depth before schema compilation.
	decoder := jsontext.NewDecoder(bytes.NewReader(data))
	for {
		token, err := decoder.ReadToken()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return Manifest{}, errors.New("invalid JSON")
		}
		if token.Kind() == 'n' {
			path := string(decoder.StackPointer())
			if !strings.HasPrefix(path, "/settings_schema/") {
				return Manifest{}, errors.New("manifest fields must not be null")
			}
		}
		if decoder.StackDepth() > 64 {
			return Manifest{}, errors.New("JSON exceeds 64 nesting levels")
		}
	}
	if err := json.Unmarshal(data, &m, json.RejectUnknownMembers(true)); err != nil {
		return Manifest{}, errors.New("invalid JSON or unknown manifest field")
	}
	if err := m.validate(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

func (m Manifest) validate() error {
	switch m.Kind {
	case SubtitleProvider, Indexer, DDLHost, NotificationTarget, AnnounceParser:
	default:
		return errors.New("unsupported plug-in kind")
	}
	switch {
	case !identifier.MatchString(m.ID):
		return errors.New("invalid id")
	case m.ABI != 1:
		return errors.New("unsupported abi: expected 1")
	case len(m.Version) > 128 || !semver.MatchString(m.Version):
		return errors.New("version must be a semantic version")
	case len(m.MinHostVersion) > 128 || !semver.MatchString(m.MinHostVersion):
		return errors.New("min_host_version must be a semantic version")
	case strings.TrimSpace(m.License) == "" || len(m.License) > 256:
		return errors.New("license must be a nonempty declaration of at most 256 bytes")
	case m.MemoryMiB == nil || *m.MemoryMiB > 256:
		return errors.New("memory_mib must be declared and at most 256")
	case m.Rate == nil || m.Rate.RPS <= 0 || m.Rate.Burst == 0:
		return errors.New("rate requires positive rps and burst")
	case m.Hosts == nil || m.Capabilities == nil || m.Credentials == nil || m.Quotas == nil:
		return errors.New("hosts, capabilities, credentials and quotas must be declared")
	}

	if err := validateHosts(m.Hosts); err != nil {
		return err
	}
	if http := m.Capabilities.HTTP; http != nil {
		if http.MaxResponseBytes > 20<<20 {
			return errors.New("http.max_response_bytes exceeds 20 MiB")
		}
		if http.Hosts != nil {
			if err := validateHosts(http.Hosts); err != nil {
				return err
			}
			// Both spellings name the same egress allow-list.
			if !sameHosts(m.Hosts, http.Hosts) {
				return errors.New("http.hosts must match hosts")
			}
		}
	}
	if kv := m.Capabilities.KV; kv != nil && kv.QuotaKB == 0 {
		return errors.New("kv.quota_kb must be positive")
	}
	credentialNames := make(map[string]bool, len(m.Credentials))
	for _, credential := range m.Credentials {
		if !identifier.MatchString(credential.Name) || credentialNames[credential.Name] {
			return errors.New("invalid or duplicate credential name")
		}
		switch credential.Kind {
		case "api_key", "text", "secret":
		default:
			return errors.New("unsupported credential kind")
		}
		credentialNames[credential.Name] = true
	}
	quotaNames := make(map[string]bool, len(m.Quotas))
	for _, quota := range m.Quotas {
		if !identifier.MatchString(quota.Name) || quotaNames[quota.Name] {
			return errors.New("invalid or duplicate quota name")
		}
		switch quota.Per {
		case "second", "minute", "hour", "day", "week", "month":
		default:
			return errors.New("unsupported quota period")
		}
		switch {
		case quota.Limit != nil && (*quota.Limit == 0 || quota.LimitFromSetting != ""):
			return errors.New("quota requires one positive limit or one limit_from_setting")
		case quota.Limit == nil && !identifier.MatchString(quota.LimitFromSetting):
			return errors.New("quota requires one positive limit or one limit_from_setting")
		}
		if quota.Reset != nil && (quota.Per != "day" || !quota.Reset.valid()) {
			return errors.New("invalid daily quota reset")
		}
		quotaNames[quota.Name] = true
	}
	if err := m.validateSubtitleFields(); err != nil {
		return err
	}
	return validateSettingsSchema(m.SettingsSchema)
}

func validateHosts(hosts []string) error {
	seen := make(map[string]bool, len(hosts))
	for _, host := range hosts {
		if !validHost(host) || seen[host] {
			return errors.New("invalid or duplicate host in egress allow-list")
		}
		seen[host] = true
	}
	return nil
}

func sameHosts(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	hosts := make(map[string]bool, len(a))
	for _, host := range a {
		hosts[host] = true
	}
	for _, host := range b {
		if !hosts[host] {
			return false
		}
	}
	return true
}

func validHost(host string) bool {
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Zone() == "" && addr.String() == host
	}
	domain := strings.TrimPrefix(host, "*.")
	if len(domain) > 253 || (domain != host && !strings.Contains(domain, ".")) {
		return false
	}
	if domain != host {
		if _, err := netip.ParseAddr(domain); err == nil {
			return false
		}
	}
	for label := range strings.SplitSeq(domain, ".") {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func (r DailyReset) valid() bool {
	at, err := time.Parse("15:04", r.At)
	if err != nil || at.Format("15:04") != r.At || r.TZ == "" || r.TZ == "Local" {
		return false
	}
	_, err = time.LoadLocation(r.TZ)
	return err == nil
}

func (m Manifest) validateSubtitleFields() error {
	caps := m.Capabilities
	if m.Kind != SubtitleProvider {
		if m.Media != nil || m.Languages != nil || m.Throttle != nil || m.Flags != nil ||
			caps.Hashes != nil || caps.Claims != nil || caps.HIVerifiable != nil ||
			caps.ForcedVerifiable != nil || caps.HashVerifiable != nil {
			return errors.New("subtitle fields require kind subtitle_provider")
		}
		return nil
	}

	if len(m.Media) == 0 || !validList(m.Media, func(s string) bool { return s == "movie" || s == "episode" }) {
		return errors.New("media must list movie, episode or both")
	}
	var anyLanguage string
	if err := json.Unmarshal(m.Languages, &anyLanguage); err != nil || anyLanguage != "any" {
		var languages []string
		if err := json.Unmarshal(m.Languages, &languages); err != nil ||
			len(languages) == 0 || !validList(languages, validLanguage) {
			return errors.New("languages must be \"any\" or a nonempty list of language tags")
		}
	}
	if !validList(caps.Hashes, identifier.MatchString) || !validList(caps.Claims, identifier.MatchString) {
		return errors.New("invalid or duplicate subtitle hash or claim")
	}
	if m.Flags == nil || m.Flags.AITranslatedOptIn == nil || m.Flags.MachineTranslatedOptIn == nil {
		return errors.New("both subtitle opt-in flags must be declared")
	}
	if m.Throttle == nil {
		return errors.New("subtitle throttle overrides must be declared")
	}
	for code, value := range m.Throttle {
		if !identifier.MatchString(code) || !validThrottle(value) {
			return errors.New("invalid subtitle throttle override")
		}
	}
	return nil
}

func validList(values []string, valid func(string) bool) bool {
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		key := strings.ToLower(value)
		if seen[key] || !valid(value) {
			return false
		}
		seen[key] = true
	}
	return true
}

func validLanguage(tag string) bool {
	_, err := language.Parse(tag)
	return err == nil && !strings.Contains(tag, "_")
}

func validThrottle(data jsontext.Value) bool {
	var duration string
	if err := json.Unmarshal(data, &duration); err == nil {
		d, err := time.ParseDuration(duration)
		return err == nil && d > 0
	}
	var override struct {
		Reset *DailyReset `json:"reset"`
	}
	return json.Unmarshal(data, &override, json.RejectUnknownMembers(true)) == nil &&
		override.Reset != nil && override.Reset.valid()
}

type offlineLoader struct{}

func (offlineLoader) Load(string) (any, error) {
	return nil, errors.New("external schema resources are disabled")
}

func validateSettingsSchema(data jsontext.Value) error {
	if data.Kind() != '{' && data.Kind() != 't' && data.Kind() != 'f' {
		return errors.New("settings_schema must be a JSON Schema object or boolean")
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return errors.New("invalid settings_schema")
	}
	const location = "https://bundle.invalid/settings.json"
	compiler := jsonschema.NewCompiler()
	compiler.UseLoader(offlineLoader{})
	if err := compiler.AddResource(location, value); err != nil {
		return errors.New("invalid settings_schema resource")
	}
	if _, err := compiler.Compile(location); err != nil {
		return errors.New("invalid settings_schema or external schema reference")
	}
	return nil
}

// ParseManifest validates manifest.json bytes outside a package, for example
// a manifest stored at install.
func ParseManifest(data []byte) (Manifest, error) { return parseManifest(data) }
