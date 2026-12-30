package identity

import "testing"

func TestNormalisePairingCode(t *testing.T) {
	for input, want := range map[string]string{
		"ABCD-EFGH-JK": "ABCDEFGHJK", "abcd efgh jk": "ABCDEFGHJK", "OIL0-1234-56": "0110123456",
	} {
		if got, ok := normalisePairingCode(input); !ok || got != want {
			t.Errorf("normalise %q = %q %t, want %q", input, got, ok, want)
		}
	}
	for _, input := range []string{"", "ABCD", "ABCD-EFGH-JKM", "ABCD-EFGH-J!", "ABCU-EFGH-JK"} {
		if _, ok := normalisePairingCode(input); ok {
			t.Errorf("accepted %q", input)
		}
	}
}
