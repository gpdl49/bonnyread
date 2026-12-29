package payload

import (
	"bytes"
	"context"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// marker is a synthetic credential. No rendering may contain it.
const marker = "SYNTHETIC-PASSKEY-7f3a"

func TestFromFetchedKeepsTheCurrentClassification(t *testing.T) {
	cases := []struct {
		protocol model.ReleaseProtocol
		data     string
		want     Kind
	}{
		{model.ProtocolTorrent, "magnet:?xt=urn:btih:" + strings.Repeat("a", 40), KindMagnet},
		{model.ProtocolTorrent, "MAGNET:?xt=urn:btih:" + strings.Repeat("a", 40), KindMagnet},
		{model.ProtocolTorrent, "d8:announce4:spam4:infod4:name1:xee", KindTorrentFile},
		// The current grab path sends any non-magnet torrent bytes as a file.
		{model.ProtocolTorrent, "not bencode", KindTorrentFile},
		{model.ProtocolUsenet, "<nzb/>", KindNZB},
	}
	for _, c := range cases {
		got, err := FromFetched(c.protocol, []byte(c.data))
		if err != nil || got.Kind() != c.want || got.Kind().Protocol() != c.protocol {
			t.Fatalf("FromFetched(%s, %q) = %v, %v; want %s", c.protocol, c.data, got, err, c.want)
		}
	}
	if _, err := FromFetched(ProtocolDDL, []byte("x")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("DDL bytes must not become a payload: %v", err)
	}
	data := []byte("magnet:?xt=urn:btih:" + strings.Repeat("b", 40))
	got, _ := FromFetched(model.ProtocolTorrent, data)
	data[0] = 'X'
	if got.(Magnet).URI.Reveal()[0] != 'm' {
		t.Fatal("payload must copy the fetched bytes")
	}
}

func TestDeliverableKeepsDDLInactive(t *testing.T) {
	groups := LinkGroups{Groups: []LinkGroup{{Links: []Link{{Host: "hosta", URL: NewSecret("https://hosta.example/f/1")}}}}}
	if err := groups.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := Deliverable(groups); !errors.Is(err, ErrDDLInactive) {
		t.Fatalf("link groups must be inactive: %v", err)
	}
	if err := (AddRequest{Marker: "dl-1", Payload: groups}).Validate(); !errors.Is(err, ErrDDLInactive) {
		t.Fatalf("add request with link groups: %v", err)
	}
	valid := []Payload{
		Magnet{URI: NewSecret("magnet:?xt=urn:btih:" + strings.Repeat("c", 40))},
		TorrentFile{Metainfo: NewSecret("d4:infode")},
		NZB{Document: NewSecret("<nzb/>")},
	}
	for _, p := range valid {
		if err := (AddRequest{Marker: "dl-1", Payload: p}).Validate(); err != nil {
			t.Fatalf("%s: %v", p.Kind(), err)
		}
	}
	invalidPayloads := []Payload{nil, Magnet{URI: NewSecret("https://x.example/" + marker)}, TorrentFile{}, NZB{Document: NewSecret(" ")}}
	for _, p := range invalidPayloads {
		err := Deliverable(p)
		if !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), marker) {
			t.Fatalf("Deliverable(%v) = %v", p, err)
		}
	}
	if err := (AddRequest{Marker: "a\nb", Payload: valid[0]}).Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("marker with a newline: %v", err)
	}
}

func TestLinkGroupValidationNeverQuotesTheURL(t *testing.T) {
	bad := []LinkGroup{
		{},
		{Links: []Link{{Host: "Host A", URL: NewSecret("https://h.example/" + marker)}}},
		{Links: []Link{{Host: "hosta", URL: NewSecret("ftp://h.example/" + marker)}}},
		{Links: []Link{{Host: "hosta", URL: NewSecret("https://user:" + marker + "@h.example/")}}},
		{Links: []Link{{Host: "hosta", URL: NewSecret("https://h.example/\r\n" + marker)}}},
		{Size: -1, Links: []Link{{Host: "hosta", URL: NewSecret("https://h.example/")}}},
		{Coverage: Coverage{Key: "issue", First: 3, Last: 1}, Links: []Link{{Host: "hosta", URL: NewSecret("https://h.example/")}}},
	}
	for i, group := range bad {
		err := LinkGroups{Groups: []LinkGroup{group}}.Validate()
		if !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), marker) {
			t.Fatalf("case %d: %v", i, err)
		}
	}
}

func TestCoverageOverlap(t *testing.T) {
	issue := func(first, last int) Coverage { return Coverage{Key: "issue", First: first, Last: last} }
	cases := []struct {
		a, b Coverage
		want bool
	}{
		{Coverage{}, issue(1, 1), true},
		{issue(1, 5), issue(5, 9), true},
		{issue(1, 4), issue(5, 9), false},
		{issue(1, 4), Coverage{Key: "volume", First: 9, Last: 9}, true},
	}
	for _, c := range cases {
		if c.a.Overlaps(c.b) != c.want || c.b.Overlaps(c.a) != c.want {
			t.Fatalf("%v overlaps %v: want %v", c.a, c.b, c.want)
		}
	}
}

// TestSecretBearingValuesNeverRender covers every public rendering path:
// fmt verbs, errors, slog text and JSON handlers, encoding/json, encoding/gob.
func TestSecretBearingValuesNeverRender(t *testing.T) {
	secret := NewSecret("https://tracker.example/announce?passkey=" + marker)
	link := Link{Host: "hosta", URL: secret}
	resolution := Resolution{URL: secret, Headers: map[string]Secret{"Authorization": secret},
		Cookies: []Cookie{{Name: "session", Value: secret}}}
	values := map[string]any{
		"secret":     secret,
		"torrent":    TorrentFile{Metainfo: secret},
		"magnet":     Magnet{URI: NewSecret("magnet:?xt=urn:btih:" + strings.Repeat("d", 40) + "&tr=" + marker)},
		"nzb":        NZB{Document: secret},
		"groups":     LinkGroups{Groups: []LinkGroup{{Links: []Link{link}}}},
		"group":      LinkGroup{Links: []Link{link}},
		"link":       link,
		"resolution": resolution,
		"plan":       Plan{Groups: []PlannedGroup{{Links: []PlannedLink{{Host: "hosta", Resolution: resolution}}}}},
		"add":        AddRequest{Marker: "dl-1", Payload: NZB{Document: secret}},
		"addPointer": &AddRequest{Marker: "dl-1", Payload: Magnet{URI: secret}},
		"error":      fmt.Errorf("add failed for %v", Magnet{URI: secret}),
	}
	for name, value := range values {
		var rendered bytes.Buffer
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%T"} {
			fmt.Fprintf(&rendered, verb+"\n", value)
		}
		fmt.Fprintln(&rendered, value)
		slog.New(slog.NewTextHandler(&rendered, nil)).Info("grab", "value", value)
		slog.New(slog.NewJSONHandler(&rendered, nil)).Info("grab", "value", value)
		if data, err := json.Marshal(value); err == nil {
			rendered.Write(data)
		}
		var encoded bytes.Buffer
		_ = gob.NewEncoder(&encoded).Encode(value)
		rendered.Write(encoded.Bytes())
		if strings.Contains(rendered.String(), marker) || strings.Contains(rendered.String(), "passkey") {
			t.Fatalf("%s leaked:\n%s", name, rendered.String())
		}
	}
	if secret.Reveal() != "https://tracker.example/announce?passkey="+marker {
		t.Fatal("Reveal must return the value")
	}
	var into Secret
	if json.Unmarshal([]byte(`"x"`), &into) == nil || into.UnmarshalText([]byte("x")) == nil {
		t.Fatal("secrets must not be decoded from public input")
	}
	if summary, _ := json.Marshal(TorrentFile{Metainfo: NewSecret("d4:infode")}); string(summary) != `{"kind":"torrent_file","bytes":9}` {
		t.Fatalf("summary = %s", summary)
	}
}

type fakeHosts struct {
	results map[string]error
	calls   []string
}

func (f *fakeHosts) Resolve(_ context.Context, link Link) (Resolution, error) {
	f.calls = append(f.calls, link.URL.Reveal())
	if err := f.results[link.URL.Reveal()]; err != nil {
		return Resolution{}, err
	}
	return Resolution{URL: NewSecret(link.URL.Reveal() + "?token=" + marker),
		Headers: map[string]Secret{"Referer": NewSecret("https://site.example/")},
		Cookies: []Cookie{{Name: "sid", Value: NewSecret(marker)}}}, nil
}

func link(host, path string) Link {
	return Link{Host: host, URL: NewSecret("https://" + host + ".example/" + path)}
}

func TestResolveOrdersByPreferenceAndDropsDeadLinks(t *testing.T) {
	groups := LinkGroups{Groups: []LinkGroup{
		{Size: 9 << 30, Links: []Link{link("hosta", "big")}},                                      // 0: large, preferred host
		{Size: 1 << 30, Links: []Link{link("hostc", "whole")}},                                    // 1: unlisted host
		{Size: 1 << 30, Links: []Link{link("hostb", "part1"), link("hostb", "dead")}},             // 2: one dead link
		{Size: 1 << 30, Links: []Link{link("hosta", "whole")}},                                    // 3: preferred, whole release
		{Coverage: Coverage{Key: "issue", First: 1, Last: 1}, Links: []Link{link("hostc", "i1")}}, // 4
	}}
	hosts := &fakeHosts{results: map[string]error{
		"https://hostb.example/dead":  fmt.Errorf("gone: https://hostb.example/dead?k=%s: %w", marker, ErrLinkDead),
		"https://hosta.example/whole": errors.New("transient failure at https://hosta.example/whole?k=" + marker),
	}}
	plan, err := Resolve(context.Background(), groups, hosts, Preferences{Hosts: []string{"hosta", "hostb"}, AvoidAbove: 4 << 30})
	if err != nil {
		t.Fatal(err)
	}
	// Order: 3 (hosta), 2 (hostb), 1 and 4 (unlisted), 0 (large). Group 3
	// fails transiently, group 2 has a dead link, group 1 covers the whole
	// release, so group 4 (issue 1) and group 0 overlap it and are skipped.
	if len(plan.Groups) != 1 || plan.Groups[0].Index != 1 {
		t.Fatalf("plan groups = %+v", plan.Groups)
	}
	if len(plan.Dead) != 1 || plan.Dead[0].Group != 2 || plan.Dead[0].Link != 1 || !errors.Is(&plan.Dead[0], ErrLinkDead) {
		t.Fatalf("dead = %+v", plan.Dead)
	}
	if len(plan.Failures) != 1 || plan.Failures[0].Group != 3 || !errors.Is(&plan.Failures[0], ErrUnavailable) {
		t.Fatalf("failures = %+v", plan.Failures)
	}
	rendered := fmt.Sprintf("%+v %v %v", plan, plan.Dead[0].Error(), plan.Failures[0].Error())
	if strings.Contains(rendered, marker) || strings.Contains(rendered, "/dead") {
		t.Fatalf("plan or link errors leaked resolver text: %s", rendered)
	}
	header := plan.Groups[0].Links[0].Resolution.Header()
	if header.Get("Referer") != "https://site.example/" || header.Get("Cookie") != "sid="+marker {
		t.Fatalf("header = %v", header)
	}
	if want := []string{"https://hosta.example/whole", "https://hostb.example/part1", "https://hostb.example/dead", "https://hostc.example/whole"}; strings.Join(hosts.calls, " ") != strings.Join(want, " ") {
		t.Fatalf("calls = %v", hosts.calls)
	}
}

func TestResolveChoosesNonOverlappingParts(t *testing.T) {
	issue := func(first, last int) Coverage { return Coverage{Key: "issue", First: first, Last: last} }
	groups := LinkGroups{Groups: []LinkGroup{
		{Coverage: issue(1, 5), Links: []Link{link("hosta", "1-5")}},
		{Coverage: issue(3, 8), Links: []Link{link("hosta", "3-8")}},
		{Coverage: issue(6, 8), Links: []Link{link("hosta", "6-8")}},
	}}
	plan, err := Resolve(context.Background(), groups, &fakeHosts{}, Preferences{})
	if err != nil || len(plan.Groups) != 2 || plan.Groups[0].Index != 0 || plan.Groups[1].Index != 2 {
		t.Fatalf("plan = %+v, %v", plan.Groups, err)
	}
}

func TestResolveFailureClassification(t *testing.T) {
	early, late := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC), time.Date(2026, 1, 1, 2, 0, 0, 0, time.UTC)
	groups := LinkGroups{Groups: []LinkGroup{{Links: []Link{link("hosta", "a")}}, {Links: []Link{link("hostb", "b")}}}}
	cases := []struct {
		name    string
		results map[string]error
		check   func(error) bool
	}{
		{"dead", map[string]error{"https://hosta.example/a": ErrLinkDead, "https://hostb.example/b": ErrLinkDead},
			func(err error) bool { return errors.Is(err, ErrNoWorkingLinks) }},
		{"challenge", map[string]error{"https://hosta.example/a": ErrChallenge, "https://hostb.example/b": ErrLinkDead},
			func(err error) bool { return errors.Is(err, ErrChallenge) }},
		{"quota", map[string]error{"https://hosta.example/a": &QuotaError{RetryAt: late}, "https://hostb.example/b": fmt.Errorf("x: %w", &QuotaError{RetryAt: early})},
			func(err error) bool { var q *QuotaError; return errors.As(err, &q) && q.RetryAt.Equal(early) }},
	}
	for _, c := range cases {
		plan, err := Resolve(context.Background(), groups, &fakeHosts{results: c.results}, Preferences{})
		if !c.check(err) || len(plan.Groups) != 0 || len(plan.Dead)+len(plan.Failures) != 2 {
			t.Fatalf("%s: %+v, %v", c.name, plan, err)
		}
	}
}

type badHosts struct{ resolution Resolution }

func (b badHosts) Resolve(context.Context, Link) (Resolution, error) { return b.resolution, nil }

func TestResolveRejectsUnsafeResolutionsAndMissingResolver(t *testing.T) {
	groups := LinkGroups{Groups: []LinkGroup{{Links: []Link{link("hosta", "a")}}}}
	if _, err := Resolve(context.Background(), groups, nil, Preferences{}); !errors.Is(err, ErrDDLInactive) {
		t.Fatalf("nil resolver: %v", err)
	}
	unsafe := []Resolution{
		{URL: NewSecret("file:///etc/" + marker)},
		{URL: NewSecret("https://h.example/"), Headers: map[string]Secret{"X-Token": NewSecret(marker + "\r\nInjected: 1")}},
		{URL: NewSecret("https://h.example/"), Headers: map[string]Secret{"Bad Header": NewSecret("v")}},
		{URL: NewSecret("https://h.example/"), Cookies: []Cookie{{Name: "sid", Value: NewSecret("a;b")}}},
	}
	for i, resolution := range unsafe {
		plan, err := Resolve(context.Background(), groups, badHosts{resolution}, Preferences{})
		if !errors.Is(err, ErrNoWorkingLinks) || len(plan.Failures) != 1 || strings.Contains(plan.Failures[0].Error(), marker) {
			t.Fatalf("case %d: %+v, %v", i, plan, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Resolve(ctx, groups, &fakeHosts{}, Preferences{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}
