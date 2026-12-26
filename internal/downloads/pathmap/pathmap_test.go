//go:build !windows

package pathmap

import (
	"errors"
	"testing"
)

func TestLongestPrefixWinsBothWays(t *testing.T) {
	m, err := New([]Mapping{
		{Remote: "/downloads", Local: "/srv/media/downloads"},
		{Remote: "/downloads/bonnyread/", Local: "/fast/bonnyread"},
		{Remote: "/", Local: "/mnt/client-root"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ remote, local string }{
		{"/downloads/other/x.mkv", "/srv/media/downloads/other/x.mkv"},
		{"/downloads/bonnyread/0193/a b.mkv", "/fast/bonnyread/0193/a b.mkv"},
		{"/downloads/bonnyread", "/fast/bonnyread"},
		{"/downloads", "/srv/media/downloads"},
		{"/data/x", "/mnt/client-root/data/x"},
	} {
		if got := m.ToLocal(tc.remote); got != tc.local {
			t.Errorf("ToLocal(%q) = %q, want %q", tc.remote, got, tc.local)
		}
		if got := m.ToRemote(tc.local); got != tc.remote {
			t.Errorf("ToRemote(%q) = %q, want %q", tc.local, got, tc.remote)
		}
	}
}

func TestComponentBoundariesAndPassThrough(t *testing.T) {
	m, err := New([]Mapping{{Remote: "/data", Local: "/srv/data"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/database/x", "relative/data", "", "/elsewhere"} {
		if got := m.ToLocal(p); got != p {
			t.Errorf("ToLocal(%q) = %q, want unchanged", p, got)
		}
	}
	if got := m.ToRemote("/srv/database"); got != "/srv/database" {
		t.Errorf("ToRemote crossed a component boundary: %q", got)
	}
	if got := (Map{}).ToRemote("/srv/data/x"); got != "/srv/data/x" {
		t.Errorf("empty map changed %q", got)
	}
}

func TestNewRejectsInvalidMappings(t *testing.T) {
	for name, tc := range map[string]struct {
		in   []Mapping
		want error
	}{
		"relative remote":  {[]Mapping{{Remote: "data", Local: "/srv"}}, ErrInvalid},
		"relative local":   {[]Mapping{{Remote: "/data", Local: "srv"}}, ErrInvalid},
		"unclean remote":   {[]Mapping{{Remote: "/data/../etc", Local: "/srv"}}, ErrInvalid},
		"windows remote":   {[]Mapping{{Remote: `D:\Downloads`, Local: "/srv"}}, ErrInvalid},
		"newline":          {[]Mapping{{Remote: "/da\nta", Local: "/srv"}}, ErrInvalid},
		"duplicate remote": {[]Mapping{{Remote: "/data", Local: "/a"}, {Remote: "/data/", Local: "/b"}}, ErrDuplicate},
		"duplicate local":  {[]Mapping{{Remote: "/a", Local: "/srv"}, {Remote: "/b", Local: "/srv/"}}, ErrDuplicate},
		"too many":         {make([]Mapping, MaxMappings+1), ErrTooMany},
	} {
		if _, err := New(tc.in); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
	}
}
