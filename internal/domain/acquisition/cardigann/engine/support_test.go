package engine

import (
	"strings"
	"testing"
)

func TestCatalogueSupport(t *testing.T) {
	const search = `
search:
  paths:
    - path: browse
  rows: {selector: tr}
  fields:
    title: {selector: td}
`
	for _, tc := range []struct{ name, login, path, reason string }{
		{name: "post", login: "login: {method: post}"},
		{name: "form", login: "login: {method: form}"},
		{name: "cookie", login: "login: {method: cookie}"},
		{name: "get", login: "login: {method: get}"},
		{name: "oneurl", login: "login: {method: oneurl}"},
		{name: "oauth", login: "login: {method: oauth}", reason: "unsupported sign-in method: oauth"},
		{name: "captcha", login: "login: {method: form, captcha: {type: simpleCaptcha}}", reason: "unsupported sign-in captcha"},
		{name: "post-with-selector", login: "login: {method: post, selectorinputs: {token: {selector: input}}}", reason: "uses sign-in form fields"},
		{name: "external-login", login: "login: {method: post, path: 'https://elsewhere.invalid/'}", reason: "signs in through a separate address"},
		{name: "external-search", path: "https://elsewhere.invalid/", reason: separateSearchAddress},
		{name: "thepiratebay", reason: separateSearchAddress},
		{name: "yts", reason: separateSearchAddress},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := "id: " + tc.name + "\nname: Fixture\nlinks: [https://tracker.invalid/]\ncaps: {}\nsettings: [{name: cookie, type: text}, {name: oneurl, type: text}]\n" + tc.login + search
			if tc.path != "" {
				body = strings.Replace(body, "path: browse", "path: "+tc.path, 1)
			}
			def, err := Parse(tc.name+".yml", []byte(body))
			if err != nil {
				t.Fatal(err)
			}
			if reason := def.UnsupportedReason(); reason != "" && tc.reason == "" || !strings.Contains(reason, tc.reason) {
				t.Errorf("reason %q, want %q", reason, tc.reason)
			}
		})
	}
}
