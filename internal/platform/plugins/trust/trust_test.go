package trust

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"testing"
)

// A vector produced by the minisign CLI (aead/minisign internal/testdata,
// MIT), proving format compatibility.
const (
	vectorKey = "untrusted comment: minisign public key C373193807678450\nRWRQhGcHOBlzw4CoKyugkk4ioDfoxlXxC9LBx+VNhJ3w9w+cAxgvPsuo\n"
	vectorSig = "untrusted comment: signature from minisign secret key\n" +
		"RWRQhGcHOBlzwxrJCyuC+rJfHSfyRKRxkuwa3JJ0bWEs7RHjL1OUmqnTr+V1B9JzFuJIH/ybR2Eus9oEZKt9RbitpF/L4D3+5wg=\n" +
		"trusted comment: timestamp:1614549543\tfile:message.txt\n" +
		"P/722+ynQ+tIy0qadFHwLx5MsyNz/jDKJkDWQj4dDD2OKnVte8m/M14mwPE/1NMwzShPMSBhMXqZGdbe+UZjDg==\n"
)

func TestMinisignVector(t *testing.T) {
	key, err := ParsePublicKey(vectorKey)
	if err != nil {
		t.Fatal(err)
	}
	if key.KeyID() != "C373193807678450" {
		t.Fatalf("key id %s", key.KeyID())
	}
	signed, s, err := Verify([]PublicKey{key}, []byte("Hello World!\n"), []byte(vectorSig))
	if err != nil {
		t.Fatal(err)
	}
	if signed.KeyID() != key.KeyID() || s.TrustedComment != "timestamp:1614549543\tfile:message.txt" {
		t.Fatalf("unexpected result %v %q", signed.KeyID(), s.TrustedComment)
	}
	if _, _, err := Verify([]PublicKey{key}, []byte("Hello World?\n"), []byte(vectorSig)); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("tampered message: %v", err)
	}
	tampered := []byte(vectorSig)
	tampered[len(tampered)-10] ^= 1 // corrupt the global signature
	if _, _, err := Verify([]PublicKey{key}, []byte("Hello World!\n"), tampered); err == nil {
		t.Fatal("tampered global signature verified")
	}
}

func newKey(t *testing.T) (PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var id [8]byte
	_, _ = rand.Read(id[:])
	k, err := ParsePublicKey(PublicKey{ID: id, Key: pub}.String())
	if err != nil {
		t.Fatal(err)
	}
	return k, priv
}

func TestDecide(t *testing.T) {
	trusted, trustedPriv := newKey(t)
	other, otherPriv := newKey(t)
	manifest, wasm := []byte(`{"id":"x"}`), []byte("\x00asm")
	payload := SignedPayload(manifest, wasm)
	good := Sign(trustedPriv, trusted.ID, payload, "bonnyread")
	foreign := Sign(otherPriv, other.ID, payload, "bonnyread")
	swapped := Sign(trustedPriv, trusted.ID, SignedPayload([]byte(`{"id":"y"}`), wasm), "bonnyread")
	keys := []PublicKey{trusted}

	for _, tc := range []struct {
		name          string
		policy        Policy
		sig           []byte
		allowUnsigned bool
		want          error
		unverified    bool
	}{
		{"signed ok", AllowSigned, good, false, nil, false},
		{"none refuses everything", AllowNone, good, true, ErrPolicyNone, false},
		{"unsigned under signed", AllowSigned, nil, true, ErrUnsigned, false},
		{"untrusted under signed", AllowSigned, foreign, true, ErrUntrusted, false},
		{"manifest swapped", AllowAny, swapped, true, ErrBadSignature, false},
		{"unsigned under any without toggle", AllowAny, nil, false, ErrUnsignedNeeds, false},
		{"unsigned under any with toggle", AllowAny, nil, true, nil, true},
		{"untrusted under any with toggle", AllowAny, foreign, true, nil, true},
		{"untrusted under any without toggle", AllowAny, foreign, false, ErrUnsignedNeeds, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := Decide(tc.policy, keys, manifest, wasm, tc.sig, tc.allowUnsigned)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if err == nil && out.Unverified != tc.unverified {
				t.Fatalf("unverified %v", out.Unverified)
			}
			if err == nil && !tc.unverified && (out.Signer == nil || out.Signer.ID != trusted.ID) {
				t.Fatal("missing signer")
			}
		})
	}
}

func TestParsePolicy(t *testing.T) {
	if p, err := ParsePolicy(""); err != nil || p != AllowSigned {
		t.Fatal(p, err)
	}
	if _, err := ParsePolicy("all"); err == nil {
		t.Fatal("accepted invalid policy")
	}
}
