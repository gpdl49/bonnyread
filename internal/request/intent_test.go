package request

import (
	"reflect"
	"testing"
)

func TestLifecycle(t *testing.T) {
	children := []int64{9, 7, 9}
	pending, err := New("user-A", Scope{Kind: "tv", SlotID: "hd", EntityID: 5, ChildEntityIDs: children, IncludeSpecials: true})
	if err != nil {
		t.Fatal(err)
	}
	children[0] = 55
	pending.Scope().ChildEntityIDs[0] = 99
	wantScope := Scope{Kind: "tv", SlotID: "hd", EntityID: 5, ChildEntityIDs: []int64{7, 9}, IncludeSpecials: true}

	actions := []struct {
		to    Status
		apply func(Intent, string) (Intent, error)
	}{
		{Approved, Intent.Approve}, {Declined, Intent.Decline}, {Withdrawn, Intent.Cancel},
	}
	states := []Intent{pending}
	for _, a := range actions {
		after, err := a.apply(pending, "first-actor")
		if err != nil {
			t.Fatal(err)
		}
		states = append(states, after)
	}
	for _, before := range states {
		for _, a := range actions {
			t.Run(string(before.Status())+"/"+string(a.to), func(t *testing.T) {
				after, err := a.apply(before, "next-actor")
				allowed := before.Status() == Pending || (before.Status() == Approved && a.to == Withdrawn)
				if !allowed {
					if err == nil || !reflect.DeepEqual(after, before) {
						t.Fatalf("invalid transition returned %+v, %v", after, err)
					}
					return
				}
				if err != nil || after.Status() != a.to || after.RequestedBy() != "user-A" || !reflect.DeepEqual(after.Scope(), wantScope) {
					t.Fatalf("transition returned %+v, %v", after, err)
				}
				if a.to == Withdrawn {
					if after.WithdrawnBy() != "next-actor" || after.DecidedBy() != before.DecidedBy() {
						t.Fatalf("withdrawal attribution: %+v", after)
					}
				} else if after.DecidedBy() != "next-actor" || after.WithdrawnBy() != "" {
					t.Fatalf("decision attribution: %+v", after)
				}
			})
		}
	}
}

func TestValidation(t *testing.T) {
	movie := Scope{Kind: "movie", SlotID: "uhd", ItemID: 8}
	i, err := New("user-B", movie)
	if err != nil || !reflect.DeepEqual(i.Scope(), movie) || i.Status() != Pending || i.DecidedBy() != "" {
		t.Fatalf("new movie: %+v, %v", i, err)
	}
	if _, err := New(" ", movie); err == nil {
		t.Fatal("accepted blank requester")
	}
	for _, mutate := range []func(*Scope){
		func(s *Scope) { s.Kind = "unknown" },
		func(s *Scope) { s.SlotID = " " },
		func(s *Scope) { s.ItemID = 0 },
		func(s *Scope) { s.EntityID = 1 },
		func(s *Scope) { s.EntityID = -1 },
		func(s *Scope) { s.ItemID = -1 },
		func(s *Scope) { s.ChildEntityIDs = []int64{1} },
		func(s *Scope) { s.IncludeSpecials = true },
	} {
		s := movie
		mutate(&s)
		if _, err := New("user-B", s); err == nil {
			t.Errorf("accepted %+v", s)
		}
	}
	for _, id := range []int64{-1, 0, 5} {
		if _, err := New("user-A", Scope{Kind: "tv", SlotID: "hd", EntityID: 5, ChildEntityIDs: []int64{id}}); err == nil {
			t.Errorf("accepted child %d", id)
		}
	}
	for _, apply := range []func(Intent, string) (Intent, error){Intent.Approve, Intent.Decline, Intent.Cancel} {
		if got, err := apply(i, " "); err == nil || !reflect.DeepEqual(got, i) {
			t.Errorf("blank actor: %+v, %v", got, err)
		}
		if _, err := apply(Intent{}, "user-B"); err == nil {
			t.Error("transitioned zero intent")
		}
	}
}
