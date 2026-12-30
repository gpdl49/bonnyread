// Package trust verifies plug-in package signatures against admin-managed
// minisign (ed25519) trust keys and applies the BONNYREAD_PLUGINS_ALLOW policy
// (PLT-145, OPN-066).
//
// A package signature is a minisign signature over the payload of
// [SignedPayload], which binds manifest.json and plugin.wasm by SHA-256. An
// author signs it with the minisign CLI:
//
//	printf 'bonnyread-plugin-v1\nmanifest.json %s\nplugin.wasm %s\n' \
//	  "$(sha256sum manifest.json | cut -d' ' -f1)" \
//	  "$(sha256sum plugin.wasm | cut -d' ' -f1)" > payload
//	minisign -S -s key.sec -m payload -x signature
//
// or with [Sign]. Both the legacy ("Ed") and prehashed ("ED") algorithms are
// accepted, and the trusted comment is authenticated by the global signature.
package trust

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/blake2b"
)

// Policy is the BONNYREAD_PLUGINS_ALLOW ceiling for third-party plug-ins.
type Policy string

const (
	AllowNone   Policy = "none"
	AllowSigned Policy = "signed"
	AllowAny    Policy = "any"
)

// ParsePolicy validates a BONNYREAD_PLUGINS_ALLOW value; empty means signed.
func ParsePolicy(value string) (Policy, error) {
	switch Policy(value) {
	case "":
		return AllowSigned, nil
	case AllowNone, AllowSigned, AllowAny:
		return Policy(value), nil
	}
	return "", fmt.Errorf("BONNYREAD_PLUGINS_ALLOW must be none, signed or any, not %q", value)
}

var (
	ErrUnsigned      = errors.New("plug-in package is unsigned")
	ErrUntrusted     = errors.New("plug-in signature key is not trusted")
	ErrBadSignature  = errors.New("plug-in signature does not verify")
	ErrPolicyNone    = errors.New("BONNYREAD_PLUGINS_ALLOW=none permits only first-party plug-ins")
	ErrUnsignedNeeds = errors.New("unsigned or untrusted plug-ins need BONNYREAD_PLUGINS_ALLOW=any and allow unsigned for this install")
)

// PublicKey is a minisign ed25519 public key.
type PublicKey struct {
	ID  [8]byte
	Key ed25519.PublicKey
}

// KeyID returns the key id as minisign prints it: upper-case hex of the
// little-endian id.
func (k PublicKey) KeyID() string { return keyIDString(k.ID) }

func keyIDString(id [8]byte) string {
	var reversed [8]byte
	for i := range id {
		reversed[i] = id[7-i]
	}
	return strings.ToUpper(hex.EncodeToString(reversed[:]))
}

// String returns the base64 public key line.
func (k PublicKey) String() string {
	raw := append([]byte("Ed"), k.ID[:]...)
	return base64.StdEncoding.EncodeToString(append(raw, k.Key...))
}

// ParsePublicKey accepts a minisign public key file or its base64 line.
func ParsePublicKey(text string) (PublicKey, error) {
	line := ""
	for l := range strings.SplitSeq(strings.TrimSpace(text), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "untrusted comment:") {
			continue
		}
		if line != "" {
			return PublicKey{}, errors.New("public key has more than one key line")
		}
		line = l
	}
	raw, err := base64.StdEncoding.DecodeString(line)
	if err != nil || len(raw) != 2+8+ed25519.PublicKeySize || string(raw[:2]) != "Ed" {
		return PublicKey{}, errors.New("invalid minisign public key")
	}
	var k PublicKey
	copy(k.ID[:], raw[2:10])
	k.Key = ed25519.PublicKey(bytes.Clone(raw[10:]))
	return k, nil
}

// Signature is a parsed minisign signature file.
type Signature struct {
	prehashed      bool
	KeyID          [8]byte
	sig            []byte
	TrustedComment string
	global         []byte
}

// ParseSignature parses the four-line minisign signature format.
func ParseSignature(data []byte) (Signature, error) {
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n"), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "untrusted comment:") {
		return Signature{}, errors.New("invalid minisign signature format")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(lines[1]))
	if err != nil || len(raw) != 2+8+ed25519.SignatureSize {
		return Signature{}, errors.New("invalid minisign signature line")
	}
	var s Signature
	switch string(raw[:2]) {
	case "Ed":
	case "ED":
		s.prehashed = true
	default:
		return Signature{}, errors.New("unsupported minisign signature algorithm")
	}
	copy(s.KeyID[:], raw[2:10])
	s.sig = raw[10:]
	comment, ok := strings.CutPrefix(lines[2], "trusted comment: ")
	if !ok {
		return Signature{}, errors.New("invalid minisign trusted comment")
	}
	s.TrustedComment = comment
	s.global, err = base64.StdEncoding.DecodeString(strings.TrimSpace(lines[3]))
	if err != nil || len(s.global) != ed25519.SignatureSize {
		return Signature{}, errors.New("invalid minisign global signature")
	}
	return s, nil
}

// SignedPayload is the message a package signature covers. It binds both
// package entries, so neither the manifest's grants nor the module can be
// swapped under a valid signature.
func SignedPayload(manifestJSON, wasm []byte) []byte {
	m, w := sha256.Sum256(manifestJSON), sha256.Sum256(wasm)
	return fmt.Appendf(nil, "bonnyread-plugin-v1\nmanifest.json %x\nplugin.wasm %x\n", m, w)
}

// Verify checks signature over message against the trust keys and returns
// the key that signed it.
func Verify(keys []PublicKey, message, signature []byte) (PublicKey, Signature, error) {
	s, err := ParseSignature(signature)
	if err != nil {
		return PublicKey{}, Signature{}, fmt.Errorf("%w: %v", ErrBadSignature, err)
	}
	for _, key := range keys {
		if key.ID != s.KeyID {
			continue
		}
		signed := message
		if s.prehashed {
			sum := blake2b.Sum512(message)
			signed = sum[:]
		}
		if !ed25519.Verify(key.Key, signed, s.sig) {
			return PublicKey{}, Signature{}, ErrBadSignature
		}
		if !ed25519.Verify(key.Key, append(bytes.Clone(s.sig), s.TrustedComment...), s.global) {
			return PublicKey{}, Signature{}, fmt.Errorf("%w: trusted comment", ErrBadSignature)
		}
		return key, s, nil
	}
	return PublicKey{}, Signature{}, fmt.Errorf("%w: key %s", ErrUntrusted, keyIDString(s.KeyID))
}

// Sign produces a prehashed minisign signature, for tooling and tests.
func Sign(private ed25519.PrivateKey, id [8]byte, message []byte, trustedComment string) []byte {
	sum := blake2b.Sum512(message)
	sig := ed25519.Sign(private, sum[:])
	global := ed25519.Sign(private, append(bytes.Clone(sig), trustedComment...))
	line := append(append([]byte("ED"), id[:]...), sig...)
	return fmt.Appendf(nil, "untrusted comment: signature from bonnyread\n%s\ntrusted comment: %s\n%s\n",
		base64.StdEncoding.EncodeToString(line), trustedComment, base64.StdEncoding.EncodeToString(global))
}

// Outcome is the trust decision for one third-party install.
type Outcome struct {
	// Signer is the verifying key, nil when the package is accepted unsigned.
	Signer *PublicKey
	// Unverified is true when the package runs without a trusted signature.
	Unverified bool
}

// Decide applies PLT-145 to a third-party package. allowUnsigned is the
// administrator's per-install choice. A present signature that fails to
// verify is always refused, even under any: it indicates tampering.
func Decide(policy Policy, keys []PublicKey, manifestJSON, wasm, signature []byte, allowUnsigned bool) (Outcome, error) {
	if policy == AllowNone {
		return Outcome{}, ErrPolicyNone
	}
	if len(signature) != 0 {
		key, _, err := Verify(keys, SignedPayload(manifestJSON, wasm), signature)
		switch {
		case err == nil:
			return Outcome{Signer: &key}, nil
		case errors.Is(err, ErrUntrusted) && policy == AllowAny && allowUnsigned:
			return Outcome{Unverified: true}, nil
		default:
			if errors.Is(err, ErrUntrusted) && policy == AllowAny {
				return Outcome{}, fmt.Errorf("%w (%v)", ErrUnsignedNeeds, err)
			}
			return Outcome{}, err
		}
	}
	if policy == AllowAny && allowUnsigned {
		return Outcome{Unverified: true}, nil
	}
	if policy == AllowAny {
		return Outcome{}, ErrUnsignedNeeds
	}
	return Outcome{}, ErrUnsigned
}
