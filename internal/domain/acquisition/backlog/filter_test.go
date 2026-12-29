package backlog

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/library/wanted"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func parse(t *testing.T, raw string) *model.FilterNode {
	t.Helper()
	var n model.FilterNode
	if err := json.Unmarshal([]byte(raw), &n); err != nil {
		t.Fatal(err)
	}
	return &n
}

func TestValidate(t *testing.T) {
	for raw, want := range map[string]string{
		`{"type":"group","match":"all","children":[{"type":"rule","field":"year","operator":"gte","value":2000}]}`: "",
		`{"type":"group","match":"both"}`:                                                                                                                   "filter.match",
		`{"type":"rule","field":"genres","operator":"contains","value":"Drama"}`:                                                                            "not available",
		`{"type":"rule","field":"colour","operator":"is","value":"red"}`:                                                                                    "unknown field",
		`{"type":"rule","field":"year","operator":"contains","value":1}`:                                                                                    "does not apply",
		`{"type":"rule","field":"year","operator":"gt","value":"x"}`:                                                                                        "takes a number",
		`{"type":"rule","field":"release_date","operator":"in_last","value":0}`:                                                                             "positive number of days",
		`{"type":"rule","field":"release_date","operator":"before","value":"2020-01-01"}`:                                                                   "",
		`{"type":"rule","field":"reason","operator":"is_empty","value":"x"}`:                                                                                "takes no value",
		`{"type":"rule","field":"year","operator":"between","value":[1990]}`:                                                                                "two values",
		`{"type":"rule","field":"monitored","operator":"is","value":"yes"}`:                                                                                 "true or false",
		`{"type":"group","match":"any","children":[{"type":"group","match":"all","children":[{"type":"rule","field":"slot","operator":"in","value":[]}]}]}`: "filter.children[0].children[0].value",
	} {
		err := Validate(parse(t, raw))
		if (err == nil) != (want == "") || (err != nil && !strings.Contains(err.Error(), want)) {
			t.Errorf("Validate(%s) = %v, want %q", raw, err, want)
		}
	}
	deep := `{"type":"rule","field":"year","operator":"gt","value":1}`
	for range maxFilterDepth {
		deep = `{"type":"group","match":"all","children":[` + deep + `]}`
	}
	if err := Validate(parse(t, deep)); err == nil || !strings.Contains(err.Error(), "nest") {
		t.Errorf("deep filter = %v", err)
	}
}

func TestMatch(t *testing.T) {
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	v := Values{
		Strings: map[string]string{"media_kind": "tv", "series_title": "Quiet Harbor", "series_status": "ended"},
		Sets:    map[string][]string{"reason": {string(wanted.Missing)}, "quality": {"WEBDL-1080p"}},
		Bools:   map[string]bool{"monitored": true, "special": false},
		Numbers: map[string]float64{"year": 2019, "season_number": 2},
		Dates:   map[string]time.Time{"release_date": now.Add(-10 * 24 * time.Hour)},
	}
	for raw, want := range map[string]bool{
		`{"type":"group","match":"all","children":[]}`:                                      true,
		`{"type":"group","match":"any","children":[]}`:                                      false,
		`{"type":"rule","field":"series_title","operator":"contains","value":"harbor"}`:     true,
		`{"type":"rule","field":"series_title","operator":"is_not","value":"Quiet Harbor"}`: false,
		`{"type":"rule","field":"title","operator":"is_not","value":"x"}`:                   true, // null
		`{"type":"rule","field":"year","operator":"between","value":[2020,2010]}`:           true,
		`{"type":"rule","field":"episode_number","operator":"gt","value":0}`:                false, // null
		`{"type":"rule","field":"episode_number","operator":"neq","value":3}`:               true,
		`{"type":"rule","field":"reason","operator":"contains","value":"cutoff_unmet"}`:     false,
		`{"type":"rule","field":"release_group","operator":"is_empty"}`:                     true,
		`{"type":"rule","field":"release_date","operator":"in_last","value":14}`:            true,
		`{"type":"rule","field":"release_date","operator":"not_in_last","value":14}`:        false,
		`{"type":"rule","field":"last_searched","operator":"not_in_last","value":7}`:        true, // never searched
		`{"type":"rule","field":"last_searched","operator":"before","value":"2026-01-01"}`:  false,
		`{"type":"rule","field":"monitored","operator":"is_not","value":false}`:             true,
		`{"type":"rule","field":"media_kind","operator":"in","value":["movie","TV"]}`:       true,
		`{"type":"group","match":"any","children":[{"type":"rule","field":"year","operator":"lt","value":2000},{"type":"rule","field":"series_status","operator":"is","value":"ended"}]}`: true,
		`{"type":"group","match":"all","children":[{"type":"rule","field":"year","operator":"lt","value":2000},{"type":"rule","field":"series_status","operator":"is","value":"ended"}]}`: false,
	} {
		n := parse(t, raw)
		if err := Validate(n); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if got := Match(n, v, now); got != want {
			t.Errorf("Match(%s) = %t, want %t", raw, got, want)
		}
	}
	if !Match(nil, v, now) {
		t.Error("nil filter did not match")
	}
	if needs := Needs(parse(t, `{"type":"group","match":"all","children":[{"type":"rule","field":"size","operator":"gt","value":1}]}`)); !needs["size"] || len(needs) != 1 {
		t.Errorf("needs = %v", needs)
	}
}

func TestSelect(t *testing.T) {
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	at := func(days int) *time.Time { t := now.Add(-time.Duration(days) * 24 * time.Hour); return &t }
	score := func(n int) *int { return &n }
	cands := []Candidate{
		{Row: wanted.Row{ItemSlotID: 1, ReleasedAt: at(100), Reasons: []wanted.Reason{wanted.CutoffUnmet}, Score: score(50)}, LastSearchedAt: at(3), Eligible: true},
		{Row: wanted.Row{ItemSlotID: 2, ReleasedAt: at(1), Reasons: []wanted.Reason{wanted.Missing}}, Eligible: true},
		{Row: wanted.Row{ItemSlotID: 3, ReleasedAt: at(50), Reasons: []wanted.Reason{wanted.FormatBelowCutoff}, Score: score(-10)}, LastSearchedAt: at(20), Eligible: true},
		{Row: wanted.Row{ItemSlotID: 4, ReleasedAt: at(0), Reasons: []wanted.Reason{wanted.Missing}}, LastSearchedAt: at(0), Eligible: false},
	}
	ids := func(cs []Candidate) []int64 {
		out := []int64{}
		for _, c := range cs {
			out = append(out, c.ItemSlotID)
		}
		return out
	}
	check := func(selector string, n int, want ...int64) {
		t.Helper()
		got := ids(Select(cands, selector, n, 42, now))
		if len(got) != len(want) {
			t.Fatalf("%s = %v, want %v", selector, got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("%s = %v, want %v", selector, got, want)
			}
		}
	}
	check(OldestSearchFirst, 3, 2, 3, 1)
	check(NewestFirst, 2, 2, 3)
	check(LowestScore, 3, 2, 3, 1)
	if got := Select(cands, Random, 10, 42, now); len(got) != 3 {
		t.Fatalf("random returned %d", len(got))
	}
	// Deterministic for a seed, and never an ineligible pair.
	a, b := ids(Select(cands, BalancedWeighted, 3, 7, now)), ids(Select(cands, BalancedWeighted, 3, 7, now))
	for i := range a {
		if a[i] != b[i] || a[i] == 4 {
			t.Fatalf("weighted = %v / %v", a, b)
		}
	}
	// Over many seeds the never-searched missing pair is picked first most.
	first := map[int64]int{}
	for seed := range uint64(400) {
		first[Select(cands, BalancedWeighted, 1, seed, now)[0].ItemSlotID]++
	}
	if first[2] <= first[1] || first[2] <= first[3] {
		t.Errorf("weighted first picks = %v", first)
	}
	if j := Jitter(5, 10*time.Minute); j < 0 || j >= time.Minute || j != Jitter(5, 10*time.Minute) {
		t.Errorf("jitter = %v", j)
	}
}
