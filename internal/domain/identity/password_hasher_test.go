package identity

import (
	"strings"
	"testing"
)

func TestConfiguredPasswordHash(t *testing.T) {
	const password = "synthetic fixture password"
	low := newPasswordHasher(PasswordHashConfig{MemoryKiB: 19456, Iterations: 2, Parallelism: 1})
	phc, err := low.newHash(password)
	if err != nil || !strings.Contains(phc, "$m=19456,t=2,p=1$") {
		t.Fatal("the password hash did not use the configured parameters")
	}
	for _, test := range []struct {
		hasher passwordHasher
		rehash bool
	}{
		{low, false},
		{newPasswordHasher(PasswordHashConfig{}), true},
	} {
		if ok, rehash, err := test.hasher.verify(t.Context(), phc, password); err != nil || !ok || rehash != test.rehash {
			t.Fatalf("verify with parameters %+v: ok=%t rehash=%t err=%v", test.hasher.PasswordHashConfig, ok, rehash, err)
		}
	}
}
