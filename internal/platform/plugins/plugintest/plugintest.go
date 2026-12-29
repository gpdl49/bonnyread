// Package plugintest builds synthetic .bnyplug packages and signing keys for
// tests of the plug-in registry, API and conformance kit.
package plugintest

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/plugins/trust"
)

// MinimalWASM is an empty WASM v1 module. It passes package validation but
// not host compilation checks.
var MinimalWASM = []byte{0, 'a', 's', 'm', 1, 0, 0, 0}

// Manifest returns a valid ABI v1 subtitle-provider manifest. Overrides
// replace top-level members with raw JSON values.
func Manifest(id, version string, overrides map[string]string) []byte {
	m := map[string]json.RawMessage{
		"id":               quote(id),
		"version":          quote(version),
		"abi":              json.RawMessage(`1`),
		"kind":             quote("subtitle_provider"),
		"min_host_version": quote("0.1.0"),
		"license":          quote("MIT"),
		"settings_schema":  json.RawMessage(`{"type":"object"}`),
		"credentials":      json.RawMessage(`[]`),
		"capabilities":     json.RawMessage(`{}`),
		"hosts":            json.RawMessage(`["api.example.test"]`),
		"memory_mib":       json.RawMessage(`16`),
		"rate":             json.RawMessage(`{"rps":1,"burst":2}`),
		"quotas":           json.RawMessage(`[]`),
		"media":            json.RawMessage(`["movie","episode"]`),
		"languages":        json.RawMessage(`["en"]`),
		"throttle":         json.RawMessage(`{}`),
		"flags":            json.RawMessage(`{"ai_translated_opt_in":false,"machine_translated_opt_in":false}`),
	}
	for k, v := range overrides {
		m[k] = json.RawMessage(v)
	}
	data, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return data
}

func quote(s string) json.RawMessage {
	data, _ := json.Marshal(s)
	return data
}

// Signer is a minisign key pair.
type Signer struct {
	Key     trust.PublicKey
	private ed25519.PrivateKey
}

// NewSigner generates a key.
func NewSigner(t testing.TB) Signer {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var id [8]byte
	_, _ = rand.Read(id[:])
	return Signer{Key: trust.PublicKey{ID: id, Key: pub}, private: priv}
}

// PublicKey returns the minisign public key file text.
func (s Signer) PublicKey() string {
	return "untrusted comment: minisign public key " + s.Key.KeyID() + "\n" + s.Key.String() + "\n"
}

// Sign signs a package payload.
func (s Signer) Sign(manifest, wasm []byte) []byte {
	return trust.Sign(s.private, s.Key.ID, trust.SignedPayload(manifest, wasm), "bonnyread test")
}

// Package zips a .bnyplug. A nil signer leaves it unsigned.
func Package(t testing.TB, manifest, wasm []byte, signer *Signer) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	entries := []struct {
		name string
		data []byte
	}{{"manifest.json", manifest}, {"plugin.wasm", wasm}}
	if signer != nil {
		entries = append(entries, struct {
			name string
			data []byte
		}{"signature", signer.Sign(manifest, wasm)})
	}
	for _, e := range entries {
		f, err := w.Create(e.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
