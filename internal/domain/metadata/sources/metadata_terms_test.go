package sources

import (
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/credentials"
)

func TestTermsPurgeCause(t *testing.T) {
	for want, status := range map[string]credentials.Status{
		"source_disabled": {Origin: credentials.OriginNone},
		"key_revoked":     {Origin: credentials.OriginUser, Validation: credentials.ValidationInvalid},
		"unreachable":     {Origin: credentials.OriginProject},
	} {
		if got := termsPurgeCause(status); got != want {
			t.Errorf("cause(%+v) = %q, want %q", status, got, want)
		}
	}
}
