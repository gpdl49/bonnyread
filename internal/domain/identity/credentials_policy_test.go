package identity

import (
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
)

func TestPermissionVocabulary(t *testing.T) {
	for perm, valid := range map[string]bool{
		"metrics:read": true, "library:execute:search": true, "library:*": true, "system:read:health": true,
		"library:execute:health": false, "nope:read": false, "library:fly": false, "library": false, "*": false,
	} {
		if access.ValidPermission(perm) != valid {
			t.Errorf("validPermission(%q) != %t", perm, valid)
		}
	}
	for preset, perms := range apiKeyPresets {
		for _, perm := range perms {
			if !access.ValidPermission(perm) {
				t.Errorf("preset %s has invalid permission %s", preset, perm)
			}
		}
	}
}
