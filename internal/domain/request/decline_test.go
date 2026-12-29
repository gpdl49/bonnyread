package request

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizeDeclineReason(t *testing.T) {
	long := strings.Repeat("é", MaxDeclineReason)
	for _, tc := range []struct {
		raw, want *string
	}{
		{nil, nil}, {new(""), nil}, {new(" \n\t"), nil},
		{new("  Other edition \n"), new("Other edition")},
		{new(" " + long + " "), &long},
	} {
		got, err := NormalizeDeclineReason(tc.raw)
		if err != nil || (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
			t.Errorf("normalized %v to %v, %v", tc.raw, got, err)
		}
	}
	for _, raw := range []string{long + "é", "a\x00b", "\xff"} {
		if _, err := NormalizeDeclineReason(&raw); !errors.Is(err, ErrInvalidDeclineReason) {
			t.Errorf("accepted %d bytes: %v", len(raw), err)
		}
	}
}
