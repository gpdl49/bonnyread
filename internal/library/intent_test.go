package library

import (
	"errors"
	"testing"
)

func TestValidateTransition(t *testing.T) {
	allowed := map[[2]Status]bool{
		{StatusPending, StatusApproved}:   true,
		{StatusPending, StatusDeclined}:   true,
		{StatusPending, StatusWithdrawn}:  true,
		{StatusApproved, StatusWithdrawn}: true,
	}
	all := []Status{StatusPending, StatusApproved, StatusDeclined, StatusWithdrawn}
	for _, from := range all {
		for _, to := range all {
			err := ValidateTransition(from, to)
			if allowed[[2]Status{from, to}] != (err == nil) {
				t.Errorf("%s → %s: %v", from, to, err)
			}
			if err != nil && !errors.Is(err, ErrTransition) {
				t.Errorf("%s → %s: %v is not ErrTransition", from, to, err)
			}
		}
	}
}

func TestInitialStatus(t *testing.T) {
	for _, tc := range []struct {
		origin       Origin
		manual, auto bool
		want         Status
	}{
		{OriginManual, false, false, StatusApproved},
		{OriginFollow, false, false, StatusApproved},
		{OriginDiskImport, false, false, StatusApproved},
		{OriginImportList, false, false, StatusApproved},
		{OriginImportList, true, false, StatusPending},
		{OriginWatchlist, false, false, StatusPending},
		{OriginWatchlist, false, true, StatusApproved},
		{OriginUserRequest, false, true, StatusApproved},
	} {
		got, err := InitialStatus(tc.origin, tc.manual, tc.auto)
		if err != nil || got != tc.want {
			t.Errorf("%+v = %s, %v", tc, got, err)
		}
	}
	if _, err := InitialStatus("other", false, false); err == nil {
		t.Error("unknown origin accepted")
	}
}

func TestReactivate(t *testing.T) {
	if Reactivate(StatusWithdrawn, StatusPending) != StatusPending || Reactivate(StatusDeclined, StatusApproved) != StatusDeclined ||
		Reactivate(StatusApproved, StatusPending) != StatusApproved {
		t.Error("reactivation")
	}
}

func TestTargetKey(t *testing.T) {
	for _, tc := range []struct{ e, i int64 }{{7, 0}, {0, 9}} {
		key, err := TargetKey(tc.e, tc.i)
		if err != nil {
			t.Fatal(err)
		}
		e, i, err := ParseTargetKey(key)
		if err != nil || e != tc.e || i != tc.i {
			t.Errorf("%s → %d %d %v", key, e, i, err)
		}
	}
	for _, tc := range []struct{ e, i int64 }{{0, 0}, {1, 1}, {-1, 0}} {
		if _, err := TargetKey(tc.e, tc.i); err == nil {
			t.Errorf("%+v accepted", tc)
		}
	}
	for _, key := range []string{"", "x:1", "e:", "e:0", "i:-3", "e:a"} {
		if _, _, err := ParseTargetKey(key); err == nil {
			t.Errorf("%q accepted", key)
		}
	}
}
