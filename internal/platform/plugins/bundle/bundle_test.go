package bundle

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"testing"
)

const baseManifest = `{
	"id":"synthetic.test",
	"version":"1.2.3-beta.1+test",
	"abi":1,
	"kind":"indexer",
	"min_host_version":"0.1.0",
	"license":"AGPL-3.0-or-later",
	"settings_schema":{"type":"object","properties":{"daily_downloads":{"type":"integer","default":null}}},
	"credentials":[{"name":"api_key","kind":"api_key","project_default":true}],
	"capabilities":{"kv":{"quota_kb":1024},"http":{"private_networks":true,"hosts":["*.example.test","api.example.test"],"max_response_bytes":20971520}},
	"hosts":["api.example.test","*.example.test"],
	"memory_mib":256,
	"rate":{"rps":2.5,"burst":4},
	"quotas":[{"name":"downloads","per":"day","limit_from_setting":"daily_downloads","reset":{"at":"00:00","tz":"UTC"}},{"name":"requests","per":"minute","limit":30}]
}`

func manifestWith(t *testing.T, changes map[string]string) string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(baseManifest), &fields); err != nil {
		t.Fatal(err)
	}
	for field, value := range changes {
		if value == "" {
			delete(fields, field)
			continue
		}
		fields[field] = json.RawMessage(value)
	}
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

type testEntry struct {
	name    string
	data    []byte
	method  uint16
	mode    os.FileMode
	comment string
}

func archiveBytes(t *testing.T, entries ...testEntry) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, entry := range entries {
		header := &zip.FileHeader{Name: entry.name, Method: entry.method, Comment: entry.comment}
		if entry.mode != 0 {
			header.SetMode(entry.mode)
		}
		file, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(entry.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func bundleEntries(manifest string) []testEntry {
	return []testEntry{
		{name: "manifest.json", data: []byte(manifest), method: zip.Deflate},
		{name: "plugin.wasm", data: bytes.Clone(wasmHeader)},
	}
}

func readBytes(data []byte) (*Package, error) {
	return Read("synthetic.bnyplug", bytes.NewReader(data), int64(len(data)))
}

func TestReadPackage(t *testing.T) {
	for _, kind := range []Kind{Indexer, DDLHost, NotificationTarget, AnnounceParser, SubtitleProvider} {
		t.Run(string(kind), func(t *testing.T) {
			changes := map[string]string{"kind": `"` + string(kind) + `"`}
			if kind == SubtitleProvider {
				changes["media"] = `["movie","episode"]`
				changes["languages"] = `["eng","por-BR","zho-Hant"]`
				changes["throttle"] = `{"too_many_requests":"1m","download_limit":{"reset":{"at":"01:00","tz":"UTC"}}}`
				changes["flags"] = `{"ai_translated_opt_in":true,"machine_translated_opt_in":false}`
				changes["capabilities"] = `{"hashes":["synthetic_hash"],"claims":["imdb_id"],"hash_verifiable":true}`
			}
			manifest := manifestWith(t, changes)
			entries := bundleEntries(manifest)
			for _, signature := range [][]byte{nil, []byte("synthetic signature bytes")} {
				entries = entries[:2]
				if signature != nil {
					entries = append(entries, testEntry{name: "signature", data: signature})
				}
				bundle, err := readBytes(archiveBytes(t, entries...))
				if err != nil {
					t.Fatal(err)
				}
				if bundle.Manifest.Kind != kind || !bundle.Manifest.Credentials[0].ProjectDefault ||
					string(bundle.ManifestJSON) != manifest || !bytes.Equal(bundle.WASM, wasmHeader) ||
					!bytes.Equal(bundle.Signature, signature) || (bundle.Signature == nil) != (signature == nil) {
					t.Fatalf("unexpected result: %+v", bundle.Manifest)
				}
			}
		})
	}
}

func TestReadRejectsInvalidZIP(t *testing.T) {
	manifest, wasm := bundleEntries(baseManifest)[0], bundleEntries(baseManifest)[1]
	t.Run("same names only", func(t *testing.T) {
		for _, name := range []string{"../signature", "/signature", "sub/signature", "sub\\signature", "SIGNATURE", "extra"} {
			t.Run(name, func(t *testing.T) {
				extra := testEntry{name: name, data: []byte("fixture")}
				if _, err := readBytes(archiveBytes(t, manifest, wasm, extra)); err == nil {
					t.Fatal("accepted unexpected entry")
				}
			})
		}
	})
	tests := map[string][]testEntry{
		"missing manifest": {wasm, {name: "signature", data: []byte("fixture")}},
		"missing wasm":     {manifest, {name: "signature", data: []byte("fixture")}},
		"duplicate":        {manifest, wasm, manifest},
		"too many":         {manifest, wasm, {name: "signature", data: []byte("fixture")}, {name: "extra", data: []byte("fixture")}},
		"symlink":          {manifest, wasm, {name: "signature", data: []byte("fixture"), mode: os.ModeSymlink | 0o777}},
		"directory":        {manifest, wasm, {name: "signature", mode: os.ModeDir | 0o755}},
		"large directory":  {{name: "manifest.json", data: manifest.data, comment: string(bytes.Repeat([]byte("x"), 65535))}, wasm},
		"empty signature":  {manifest, wasm, {name: "signature"}},
		"invalid wasm":     {manifest, {name: "plugin.wasm", data: []byte("invalid")}},
		"large manifest":   {{name: "manifest.json", data: bytes.Repeat([]byte(" "), MaxManifestBytes+1), method: zip.Deflate}, wasm},
		"large wasm":       {manifest, {name: "plugin.wasm", data: make([]byte, MaxWASMBytes+1), method: zip.Deflate}},
		"large signature":  {manifest, wasm, {name: "signature", data: make([]byte, MaxSignatureBytes+1), method: zip.Deflate}},
	}
	for name, entries := range tests {
		t.Run(name, func(t *testing.T) {
			if pkg, err := readBytes(archiveBytes(t, entries...)); err == nil || pkg != nil {
				t.Fatal("accepted invalid bundle")
			}
		})
	}
}

type unreadable struct{ t *testing.T }

func (r unreadable) ReadAt([]byte, int64) (int, error) {
	r.t.Fatal("read from a source rejected at preflight")
	return 0, io.EOF
}

func TestReadBoundsAndIntegrity(t *testing.T) {
	for _, size := range []int64{-1, 0, MaxArchiveBytes + 1} {
		if _, err := Read("synthetic.bnyplug", unreadable{t}, size); err == nil {
			t.Fatalf("accepted size %d", size)
		}
	}
	if _, err := Read("synthetic.zip", unreadable{t}, 10); err == nil {
		t.Fatal("accepted .zip extension")
	}
	if _, err := readBytes([]byte("invalid ZIP")); err == nil {
		t.Fatal("accepted invalid ZIP")
	}

	entries := bundleEntries(baseManifest)
	entries[0].data = append(entries[0].data, bytes.Repeat([]byte(" "), MaxManifestBytes-len(entries[0].data))...)
	entries[1].data = append(entries[1].data, make([]byte, MaxWASMBytes-len(entries[1].data))...)
	entries[1].method = zip.Deflate
	signature := testEntry{name: "signature", data: bytes.Repeat([]byte("s"), MaxSignatureBytes)}
	data := archiveBytes(t, append(entries, signature)...)
	if _, err := readBytes(data); err != nil {
		t.Fatalf("rejected entry at the limit: %v", err)
	}

	offset := bytes.Index(data, signature.data)
	if offset < 0 {
		t.Fatal("could not locate stored signature")
	}
	data[offset] = 'x'
	if _, err := readBytes(data); err == nil {
		t.Fatal("accepted corrupt signature entry")
	}
}
