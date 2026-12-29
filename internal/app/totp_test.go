package app

import (
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	backupservice "github.com/gpdl49/bonnyread/internal/platform/backup/service"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
)

// RFC 6238 Appendix B, SHA-1 rows: the seed is the ASCII string
// "12345678901234567890" and codes have eight digits.
var rfc6238SHA1 = []struct {
	unix int64
	code string
}{
	{59, "94287082"},
	{1111111109, "07081804"},
	{1111111111, "14050471"},
	{1234567890, "89005924"},
	{2000000000, "69279037"},
	{20000000000, "65353130"},
}

func TestTOTPMatchesRFC6238AppendixB(t *testing.T) {
	secret := []byte("12345678901234567890")
	for _, vector := range rfc6238SHA1 {
		step := totpStep(time.Unix(vector.unix, 0))
		if got := hotp(secret, uint64(step), 8); got != vector.code {
			t.Errorf("T=%d: got %s, want %s", vector.unix, got, vector.code)
		}
		// Six digits are the low-order digits of the same truncated value.
		if got, want := hotp(secret, uint64(step), totpDigits), vector.code[2:]; got != want {
			t.Errorf("T=%d six digits: got %s, want %s", vector.unix, got, want)
		}
		if matchTOTP(secret, vector.code[2:], time.Unix(vector.unix, 0)) != step {
			t.Errorf("T=%d: matchTOTP refused the current code", vector.unix)
		}
	}
}

func TestTOTPToleranceIsOneStep(t *testing.T) {
	secret := []byte("12345678901234567890")
	now := time.Unix(1234567890, 0)
	current := totpStep(now)
	for offset, accepted := range map[int64]bool{-2: false, -1: true, 0: true, 1: true, 2: false} {
		code := hotp(secret, uint64(current+offset), totpDigits)
		if got := matchTOTP(secret, code, now) == current+offset; got != accepted {
			t.Errorf("step offset %d: accepted=%t, want %t", offset, got, accepted)
		}
	}
	for _, bad := range []string{"", "12345", "1234567", "abcdef"} {
		if matchTOTP(secret, bad, now) != 0 {
			t.Errorf("accepted malformed code %q", bad)
		}
	}
}

func TestOTPAuthURIAndRecoveryCodes(t *testing.T) {
	uri := otpauthURI([]byte("12345678901234567890"), "fixture owner")
	for _, part := range []string{"otpauth://totp/Bonnyread:fixture%20owner?", "secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", "issuer=Bonnyread", "algorithm=SHA1", "digits=6", "period=30"} {
		if !strings.Contains(uri, part) {
			t.Errorf("otpauth URI %q lacks %q", uri, part)
		}
	}
	seen := map[string]bool{}
	for range 50 {
		code, err := newRecoveryCode()
		if err != nil {
			t.Fatal(err)
		}
		if len(code) != 19 || strings.Count(code, "-") != 3 || seen[code] {
			t.Fatalf("bad or repeated recovery code %q", code)
		}
		seen[code] = true
		if recoveryCodeHash(strings.ToUpper(strings.ReplaceAll(code, "-", " "))) != recoveryCodeHash(code) {
			t.Fatal("recovery code normalisation differs for case and separators")
		}
		if strings.Contains(recoveryCodeHash(code), normalizeRecoveryCode(code)) {
			t.Fatal("recovery code hash contains the code")
		}
	}
}

func TestLoopbackOnly(t *testing.T) {
	for _, tc := range []struct {
		listen, origin string
		want           bool
	}{
		{"", "", true},
		{"127.0.0.1:7979", "http://127.0.0.1:7979", true},
		{"[::1]:7979", "http://localhost:7979", true},
		{"0.0.0.0:7979", "http://127.0.0.1:7979", false},
		{":7979", "http://127.0.0.1:7979", false},
		{"192.168.1.5:7979", "http://192.168.1.5:7979", false},
		// A local reverse proxy publishes the server on another origin.
		{"127.0.0.1:7979", "https://bonnyread.example", false},
	} {
		if got := loopbackOnly(tc.listen, tc.origin); got != tc.want {
			t.Errorf("loopbackOnly(%q, %q) = %t, want %t", tc.listen, tc.origin, got, tc.want)
		}
	}
}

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

func TestBackupScheduleKeepsSlotAlignment(t *testing.T) {
	for every, want := range map[time.Duration]string{
		7 * 24 * time.Hour: "0 0 * * 1", 24 * time.Hour: "0 0 * * *", 6 * time.Hour: "0 */6 * * *",
		15 * time.Minute: "*/15 * * * *", 7 * time.Minute: "7m0s",
	} {
		if def := backupservice.ScheduleDef(every); def.Spec != want {
			t.Errorf("backup every %s: spec %q, want %q", every, def.Spec, want)
		}
	}
}

func TestAuditPruneScheduleIsFixedUTC(t *testing.T) {
	var def schedule.Def
	for _, candidate := range (&App{}).systemSchedules() {
		if candidate.Key == "system:audit.prune" {
			def = candidate
		}
	}
	spec, err := schedule.ParseSpec(def.SpecKind, def.Spec, def.TZ, "Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	before := time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)
	if got, _ := spec.Next(before, def.Key, def.JitterPct); !got.Equal(time.Date(2026, 12, 14, 3, 30, 0, 0, time.UTC)) {
		t.Fatalf("next run %s", got)
	}
}
