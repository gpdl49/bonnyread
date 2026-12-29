package drivers

import (
	"net/url"
	"testing"
)

func TestDriversAreWellFormed(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range All() {
		if d.ID == "" || seen[d.ID] || d.Name == "" || d.New == nil || len(d.Assumptions) == 0 {
			t.Errorf("driver %q is incomplete or duplicated", d.ID)
		}
		seen[d.ID] = true
		if u, err := url.Parse(d.BaseURL); err != nil || u.Scheme != "https" {
			t.Errorf("%s: base URL %q", d.ID, d.BaseURL)
		}
		if d.Caps.MaxPage <= 0 || len(d.Caps.Modes["search"]) == 0 || len(d.Caps.Categories) == 0 {
			t.Errorf("%s: caps %#v", d.ID, d.Caps)
		}
		if d.Delay() <= 0 {
			t.Errorf("%s: no request delay", d.ID)
		}
		secret := false
		for _, s := range d.Settings {
			secret = secret || s.Secret
		}
		if !secret {
			t.Errorf("%s: no secret credential setting", d.ID)
		}
		if got, ok := Lookup(d.ID); !ok || got != d {
			t.Errorf("%s: lookup failed", d.ID)
		}
	}
	if _, ok := Lookup("nope"); ok {
		t.Error("unknown driver found")
	}
}
