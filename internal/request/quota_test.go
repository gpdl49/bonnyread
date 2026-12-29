package request

import (
	"errors"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

func TestBuiltInQuota(t *testing.T) {
	for _, tc := range []struct {
		kind    slotdefinition.MediaKind
		roles   []user.Role
		limited bool
	}{
		{"movie", []user.Role{"requester"}, true},
		{"tv", []user.Role{"requester", "requester"}, true},
		{"music", []user.Role{"requester"}, false},
		{"tv", []user.Role{"member"}, false},
		{"tv", []user.Role{"requester", "member"}, false},
		{"tv", []user.Role{"member", "requester"}, false},
		{"movie", []user.Role{"service"}, false},
	} {
		quota, err := BuiltInQuota(tc.kind, tc.roles)
		if err != nil || quota.Days != 7 || quota.Validate() != nil || (quota.Limit != nil) != tc.limited || (tc.limited && *quota.Limit != 10) {
			t.Errorf("%s %v: %+v, %v", tc.kind, tc.roles, quota, err)
		}
	}
	for _, roles := range [][]user.Role{nil, {"viewer"}, {"requester", "unknown"}} {
		if _, err := BuiltInQuota("tv", roles); err == nil {
			t.Errorf("accepted roles %v", roles)
		}
	}
	if _, err := BuiltInQuota("radio", []user.Role{"requester"}); err == nil {
		t.Error("accepted unknown kind")
	}
	if (Quota{}).Validate() == nil || (Quota{Limit: new(int64(-1)), Days: 7}).Validate() == nil {
		t.Error("accepted invalid quota")
	}
}

func TestQuotaMeasure(t *testing.T) {
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	quota := Quota{Limit: new(int64(10)), Days: 7}
	usage := quota.Measure([]Charge{{at.Add(time.Hour), 4}, {at, 3}, {at.Add(-time.Hour), 0}})
	if usage.Used != 7 || *usage.Remaining != 3 || !usage.ResetsAt.Equal(at.Add(7*24*time.Hour)) {
		t.Fatalf("usage: %+v", usage)
	}
	if err := usage.Admit(3); err != nil {
		t.Fatal(err)
	}
	var over *QuotaError
	if err := usage.Admit(4); !errors.As(err, &over) || over.Requested != 4 || over.Usage.Used != 7 {
		t.Fatalf("over quota: %v", err)
	}
	// A limit lowered below current usage leaves nothing, never a negative rest.
	if low := (Quota{Limit: new(int64(5)), Days: 7}).Measure([]Charge{{at, 9}}); *low.Remaining != 0 || low.Admit(1) == nil {
		t.Fatalf("lowered limit: %+v", low)
	}
	if free := (Quota{Days: 7}).Measure([]Charge{{at, 99}}); free.Used != 99 || free.Remaining != nil || free.Admit(99) != nil {
		t.Fatalf("unlimited: %+v", free)
	}
	if empty := quota.Measure(nil); empty.ResetsAt != nil || *empty.Remaining != 10 {
		t.Fatalf("empty: %+v", empty)
	}
}

func TestSeasonSets(t *testing.T) {
	catalog := []Season{{ID: 10}, {ID: 11, Number: 1}, {ID: 12, Number: 2}, {ID: 13, Number: 3, Tombstoned: true}}
	set := func(specials bool, ids ...int64) SeasonSet {
		t.Helper()
		s, err := NewSeasonSet(catalog, ids, specials)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	for _, tc := range []struct {
		name string
		set  SeasonSet
		want int64
	}{
		{"whole", set(false), 2}, {"whole with specials", set(true), 3},
		{"two", set(false, 11, 12, 11), 2}, {"explicit specials", set(false, 10), 1},
		{"specials flag does not widen a season list", set(true, 11), 1},
	} {
		if got, err := tc.set.Units(); err != nil || got != tc.want {
			t.Errorf("%s: %d, %v; want %d", tc.name, got, err, tc.want)
		}
	}
	for _, tc := range []struct {
		name string
		a, b SeasonSet
		want bool
	}{
		{"same season", set(false, 11), set(false, 11, 12), true},
		{"different seasons", set(false, 11), set(false, 12), false},
		{"whole and season", set(false), set(false, 12), true},
		{"whole and specials", set(false), set(false, 10), false},
		{"whole with specials and specials", set(true), set(false, 10), true},
		{"both whole", set(false), set(true), true},
	} {
		if tc.a.Overlaps(tc.b) != tc.want || tc.b.Overlaps(tc.a) != tc.want {
			t.Errorf("%s: want %v", tc.name, tc.want)
		}
	}
	if _, err := NewSeasonSet(catalog, []int64{99}, false); err == nil {
		t.Error("accepted a season outside the series")
	}
	only, err := NewSeasonSet(catalog[:1], nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := only.Units(); !errors.Is(err, ErrNoSeasons) {
		t.Errorf("uncountable series: %v", err)
	}
}
