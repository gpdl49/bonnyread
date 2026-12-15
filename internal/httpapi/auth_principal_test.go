package httpapi

import "testing"

func TestAllowsAndCap(t *testing.T) {
	for _, tc := range []struct {
		grants []string
		perm   string
		want   bool
	}{
		{[]string{"*"}, "audit:read", true},
		{[]string{"library:*"}, "library:execute:grab", true},
		{[]string{"library:execute"}, "library:execute:search", true},
		{[]string{"library:execute:search"}, "library:execute:grab", false},
		{[]string{"library:execute:search"}, "library:execute", false},
		{[]string{"system:read:health"}, "system:read", false},
		{[]string{"library:read"}, "library:*", false},
		{[]string{"library:read"}, "activity:read", false},
		{nil, "library:read", false},
	} {
		if got := Allows(tc.grants, tc.perm); got != tc.want {
			t.Errorf("Allows(%v, %q) = %t, want %t", tc.grants, tc.perm, got, tc.want)
		}
	}
	key := Principal{UserID: "u", Grants: []string{"library:read"}, Cap: []string{"library:*", "audit:read"}}
	if !key.Can("library:read") || key.Can("library:create") || key.Can("audit:read") {
		t.Fatal("an API key's permissions must be the intersection of the owner's grants and the key's list")
	}
	if (Principal{UserID: "u", Grants: []string{"*"}, Cap: []string{}}).Can("library:read") {
		t.Fatal("an empty cap must grant nothing")
	}
}
