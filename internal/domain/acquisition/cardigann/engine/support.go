package engine

import (
	"net/url"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

// UnsupportedReason checks the constructs the engine needs to run a
// definition using its advertised default site. This makes no HTTP requests.
func (d *Definition) UnsupportedReason() string {
	if len(d.Links) == 0 {
		return "does not provide a usable tracker address"
	}
	base, _ := url.Parse(d.Links[0])
	if reason := d.loginBlocker(base); reason != "" {
		return reason
	}
	if blockers := definitionBlockers(d.root, nil); !blockers.Ready {
		return blockers.Blockers[0].description()
	}
	plan, err := d.extraSearchOrigins()
	if err != nil {
		return searchOriginReason(err)
	}
	for _, probe := range suiteQueries {
		if _, ok := d.caps.Modes[probe.Mode]; probe.Mode != "" && !ok {
			continue
		}
		requests, err := d.SearchRequests(base, probe.Query, d.Config(base, nil), suiteNow)
		if err != nil || len(requests) == 0 {
			return "cannot build a search request with the definition's defaults"
		}
		for _, request := range requests {
			if err := plan.check(base, request); err != nil {
				return searchOriginReason(err)
			}
		}
	}
	return ""
}

func searchOriginReason(err error) string {
	reasons := map[string]string{
		"multiple-search-origins":   "names more than one extra search origin",
		"search-origin-dynamic":     "uses a search path whose origin is variable",
		"search-origin-default":     "does not declare a usable default search origin",
		"search-origin-https":       "requires HTTPS for its extra search origin",
		"search-origin-public":      "names a non-public extra search origin",
		"search-origin-credentials": "requires credentials for its extra search origin",
	}
	reason := reasons[definitionCode(err)]
	if reason == "" {
		reason = "searches through a separate address that is unavailable for this definition"
	}
	if e, ok := err.(*DefinitionError); ok && e.Host != "" {
		reason += " (" + e.Host + ")"
	}
	return reason
}

func loginMethod(login *yaml.Node) string {
	if method := strings.ToLower(stringValue(field(login, "method"))); method != "" {
		return method
	}
	return "post"
}

func (d *Definition) loginBlocker(base *url.URL) string {
	if d.login == nil {
		return ""
	}
	method := loginMethod(d.login)
	switch method {
	case "post", "form", "cookie", "get", "oneurl":
	default:
		return "uses an unsupported sign-in method: " + method
	}
	if (method == "cookie" || method == "oneurl") &&
		!slices.ContainsFunc(d.Settings, func(s Setting) bool { return s.Name == method }) {
		return "does not declare the setting required for " + method + " sign-in"
	}
	if field(d.login, "simpleCaptcha") != nil || field(d.login, "simplecaptcha") != nil {
		return "uses an unsupported sign-in captcha"
	}
	inputs := &blockerScan{}
	inputs.inputs(field(d.login, "inputs"))
	if len(inputs.all) != 0 {
		return "uses unsupported sign-in inputs"
	}
	// Image captchas can be answered through the existing login flow.
	if captcha := field(d.login, "captcha"); captcha != nil {
		kind := stringValue(field(captcha, "type"))
		if _, ok := compileCSS(stringValue(field(captcha, "selector"))); method != "form" || !ok ||
			(kind != "" && !strings.EqualFold(kind, "image")) || stringValue(field(captcha, "input")) == "" {
			return "uses an unsupported sign-in captcha"
		}
	}
	if method != "form" {
		for _, key := range []string{"form", "selectorinputs", "getselectorinputs", "submitpath"} {
			if field(d.login, key) != nil {
				return "uses sign-in form fields with a method that cannot submit them"
			}
		}
		if strings.EqualFold(scalarString(field(d.login, "selectors")), "true") {
			return "uses sign-in form selectors with a method that cannot read them"
		}
	}
	if method == "form" {
		if selector := stringValue(field(d.login, "form")); selector != "" {
			if _, ok := compileCSS(selector); !ok {
				return "uses an unsupported sign-in form selector"
			}
		}
	}
	for _, path := range []*yaml.Node{field(d.login, "path"), field(d.login, "submitpath"), field(field(d.login, "test"), "path")} {
		if path == nil {
			continue
		}
		raw := stringValue(path)
		if strings.Contains(raw, "{{") {
			continue
		}
		if target, err := base.Parse(raw); err == nil && !sameHost(target, base) {
			return "signs in through a separate address"
		}
	}
	return ""
}

// RequiredSettings returns settings needed to establish a session when the
// definition does not supply a default. Other settings keep their defaults.
func (d *Definition) RequiredSettings() []Setting {
	out := []Setting{}
	if d.login == nil {
		return out
	}
	method := loginMethod(d.login)
	for _, setting := range d.Settings {
		if setting.Default != "" {
			continue
		}
		switch {
		case method == "cookie" && setting.Name == "cookie",
			method == "oneurl" && setting.Name == "oneurl",
			(method == "post" || method == "get" || method == "form") &&
				(setting.Name == "username" || setting.Name == "password"):
			out = append(out, setting)
		}
	}
	return out
}

// Inspect classifies a feed body for the catalogue and returns any metadata
// the runtime parser can recover.
func Inspect(name string, body []byte) (*Definition, string) {
	def, err := Parse(name, body)
	if err != nil {
		switch code := definitionCode(err); {
		case strings.Contains(code, "template"):
			return nil, "uses a template the engine cannot compile"
		case strings.Contains(code, "regex"):
			return nil, "uses an invalid regular expression"
		case strings.HasPrefix(code, "unsupported-"):
			return nil, (blocker{Kind: code}).description()
		default:
			return nil, "the definition is incomplete or invalid"
		}
	}
	return def, def.UnsupportedReason()
}
