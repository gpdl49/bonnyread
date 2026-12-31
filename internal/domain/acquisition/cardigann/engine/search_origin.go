package engine

import (
	"context"
	"net/url"
	"regexp"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"go.yaml.in/yaml/v4"
)

// An extra authority must be visible in the definition before rendering a
// query. Only a literal authority or one complete Config placeholder qualifies.
var searchAuthority = regexp.MustCompile(`^(?i:(https?:))?//(\{\{\s*\.Config\.([A-Za-z0-9_-]+)\s*\}\}|[^/?#{}]+)([/?#]|$)`)
var sitePrefix = regexp.MustCompile(`^\{\{\s*\.Config\.sitelink\s*\}\}`)
var configReference = regexp.MustCompile(`\.Config\.([A-Za-z0-9_-]+)`)

type searchOrigins struct {
	extra    *url.URL
	paths    map[int]bool
	settings map[string]string
}

func (d *Definition) extraSearchOrigins() (searchOrigins, error) {
	plan := searchOrigins{paths: map[int]bool{}, settings: map[string]string{}}
	if len(d.Links) == 0 {
		return plan, nil
	}
	base, _ := url.Parse(d.Links[0])
	paths := d.searchPaths()
	var unprovenPath bool
	for i, path := range paths {
		raw := stringValue(field(path, "path"))
		parts := searchAuthority.FindStringSubmatch(raw)
		if parts == nil {
			unprovenPath = unprovenPath || !hasFixedRelativePrefix(raw)
			continue
		}
		authority, setting := parts[2], parts[3]
		if setting != "" {
			authority = ""
			for _, s := range d.Settings {
				if s.Name == setting && !credentialSetting(s) {
					authority = s.Default
					break
				}
			}
			if authority == "" {
				return plan, definitionError("search-origin-default")
			}
		}
		target, err := base.Parse(parts[1] + "//" + authority)
		if err != nil || !isHTTP(target) || target.Path != "" || target.RawQuery != "" || target.ForceQuery || target.Fragment != "" {
			return plan, refusedHost("search-origin-default", target)
		}
		if sameHost(target, base) {
			continue
		}
		if !strings.EqualFold(parts[1], "https:") {
			return plan, refusedHost("search-origin-https", target)
		}
		if !httpx.PublicHostname(target.Hostname()) {
			return plan, refusedHost("search-origin-public", target)
		}
		if plan.extra != nil && !sameSearchOrigin(target, plan.extra) {
			return plan, refusedHost("multiple-search-origins", target)
		}
		plan.extra = target
		plan.paths[i] = true
		if setting != "" {
			plan.settings[setting] = authority
		}
	}
	if plan.extra != nil {
		if unprovenPath {
			return plan, refusedHost("search-origin-dynamic", plan.extra)
		}
		if d.login != nil || d.Private() {
			return plan, refusedHost("off-site-url", plan.extra)
		}
		for i := range paths {
			if plan.paths[i] && d.searchUsesSecret(paths[i]) {
				return plan, refusedHost("search-origin-credentials", plan.extra)
			}
		}
	}
	return plan, nil
}

// A relative path with a fixed delimiter before its first template cannot
// render a new authority. A leading site setting is checked at request time.
func hasFixedRelativePrefix(path string) bool {
	prefix, _, template := strings.Cut(path, "{{")
	if sitePrefix.MatchString(path) {
		return true
	}
	if strings.HasPrefix(prefix, "//") || strings.Contains(prefix, "://") {
		return false
	}
	return !template || (prefix != "/" && strings.ContainsAny(prefix, "/?#"))
}

func sameSearchOrigin(a, b *url.URL) bool {
	return a != nil && isHTTP(a) && a.Scheme == "https" && b != nil && sameHost(a, b)
}

func (p searchOrigins) check(base *url.URL, req SearchRequest) error {
	if p.paths[req.Path] {
		if !sameSearchOrigin(req.URL, p.extra) {
			return refusedHost("off-site-url", req.URL)
		}
		if hasCredentialInputs(req.URL.Query()) || hasCredentialInputs(req.Form) {
			return refusedHost("search-origin-credentials", req.URL)
		}
		return nil
	}
	if !sameHost(req.URL, base) {
		return refusedHost("off-site-url", req.URL)
	}
	return nil
}

func (p searchOrigins) checkSettings(def *Definition, config map[string]string) error {
	for name, value := range p.settings {
		if config[name] == value {
			continue
		}
		target, err := url.Parse("https://" + config[name])
		if err != nil || target.Hostname() == "" {
			target = p.extra
		}
		return def.refuseTarget("search-origin-setting", target, config)
	}
	return nil
}

// ExtraSearchOrigin describes the extra destination without URL credentials,
// paths or queries. A definition that cannot use the destination returns nil.
func (d *Definition) ExtraSearchOrigin() *url.URL {
	plan, err := d.extraSearchOrigins()
	if err != nil {
		return nil
	}
	return plan.extra
}

// ValidateSearchSettings checks the saved values for settings that name an
// extra search origin.
func (d *Definition) ValidateSearchSettings(base *url.URL, user map[string]string) error {
	plan, err := d.extraSearchOrigins()
	if err != nil {
		// Unsupported definitions are rejected on creation and cannot search.
		return nil
	}
	if plan.extra != nil && sameHost(base, plan.extra) {
		return refusedHost("search-origin-as-site", plan.extra)
	}
	return plan.checkSettings(d, d.Config(base, user))
}

func (d *Definition) searchUsesSecret(path *yaml.Node) bool {
	fields := []*yaml.Node{
		field(path, "path"), field(path, "inputs"), field(d.search, "headers"),
		field(d.search, "keywordsfilters"),
	}
	if inherit := field(path, "inheritinputs"); inherit == nil || inherit.Value != "false" {
		fields = append(fields, field(d.search, "inputs"))
	}
	for _, node := range fields {
		if d.referencesSecret(node) {
			return true
		}
	}
	return false
}

func (d *Definition) referencesSecret(node *yaml.Node) bool {
	if node == nil {
		return false
	}
	for _, ref := range configReference.FindAllStringSubmatch(node.Value, -1) {
		for _, setting := range d.Settings {
			if setting.Name == ref[1] && credentialSetting(setting) {
				return true
			}
		}
	}
	for _, child := range node.Content {
		if d.referencesSecret(child) {
			return true
		}
	}
	return false
}

func credentialSetting(setting Setting) bool {
	return setting.Secret() || strings.EqualFold(setting.Name, "username") ||
		strings.EqualFold(setting.Name, "oneurl") || strings.EqualFold(setting.Type, "password")
}

func hasCredentialInputs(values url.Values) bool {
	for key := range values {
		key = strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(key))
		if credentialSetting(Setting{Name: key}) {
			return true
		}
		switch key {
		case "authorization", "proxyauthorization", "accesstoken", "authtoken", "clientsecret", "sessionid":
			return true
		}
	}
	return false
}

func refusedHost(code string, target *url.URL) error {
	if target == nil || target.Hostname() == "" {
		return definitionError(code)
	}
	return &DefinitionError{Code: code, Host: target.Hostname()}
}

func (c *Client) doSearch(ctx context.Context, req SearchRequest, extra bool) (*response, error) {
	if !extra {
		return c.do(ctx, req.Method, req.URL, req.Form, req.Header, req.follow)
	}
	if c.SearchHTTP == nil {
		return nil, refusedHost("search-origin-egress", req.URL)
	}
	// Use only the headers the HTTP stack needs to send the public search.
	return c.doRequest(ctx, req.Method, req.URL, req.Form, nil, req.follow, true)
}

// An off-site target might have been rendered from a credential or returned
// by an untrusted peer. Keep a configured secret out of the diagnostic.
func (c *Client) refuseTarget(target *url.URL) error {
	return c.Def.refuseTarget("off-site-url", target, c.Config)
}

func (d *Definition) refuseTarget(code string, target *url.URL, config map[string]string) error {
	if target != nil {
		host := strings.ToLower(target.Hostname())
		for _, setting := range d.Settings {
			if value := config[setting.Name]; credentialSetting(setting) && value != "" &&
				strings.Contains(host, strings.ToLower(value)) {
				return definitionError(code)
			}
		}
	}
	return refusedHost(code, target)
}
