package plugins

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/plugins/bundle"
)

const fixtureSubtitle = "1\n00:00:01,000 --> 00:00:02,000\nhi\n"

func archiveFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/archives/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func archiveCall(t *testing.T, limits ArchiveLimits, f func(context.Context, *hostEnv, []byte) (any, error), req archiveRequest) (string, error) {
	t.Helper()
	request, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	env := Env{Manifest: manifestWith(bundle.Indexer, bundle.Capabilities{Archives: true}), Archives: limits}
	resp, err := f(t.Context(), newHostEnv(&env), request)
	if err != nil {
		return "", err
	}
	out, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	return string(out), nil
}

func wantArchiveError(t *testing.T, err error, contains string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), contains) {
		t.Fatalf("want error containing %q, got %v", contains, err)
	}
}

func TestArchiveFormats(t *testing.T) {
	want := []archiveEntry{{Name: "a.txt", Size: 5}, {Name: "dir/", Dir: true}, {Name: "dir/b.srt", Size: uint64(len(fixtureSubtitle))}}
	for _, name := range []string{"rar5.rar", "rar4.rar", "stored.7z", "lzma2.7z"} {
		t.Run(name, func(t *testing.T) {
			data := archiveFixture(t, name)
			out, err := archiveCall(t, ArchiveLimits{}, callArchiveList, archiveRequest{Data: data})
			var list struct{ Entries []archiveEntry }
			if err != nil || json.Unmarshal([]byte(out), &list) != nil || !slices.Equal(list.Entries, want) {
				t.Fatalf("list: %s %v", out, err)
			}
			for entry, content := range map[string]string{"a.txt": "hello", "dir/b.srt": fixtureSubtitle} {
				out, err := archiveCall(t, ArchiveLimits{}, callArchiveRead, archiveRequest{Data: data, Name: entry})
				var read struct{ Data []byte }
				if err != nil || json.Unmarshal([]byte(out), &read) != nil || string(read.Data) != content {
					t.Fatalf("read %s: %q %v", entry, read.Data, err)
				}
			}
			_, err = archiveCall(t, ArchiveLimits{}, callArchiveRead, archiveRequest{Data: data, Name: "dir/"})
			wantArchiveError(t, err, "not found")
			_, err = archiveCall(t, ArchiveLimits{MaxEntries: 2}, callArchiveList, archiveRequest{Data: data})
			wantArchiveError(t, err, "more than 2 entries")
			_, err = archiveCall(t, ArchiveLimits{MaxBytes: 8}, callArchiveRead, archiveRequest{Data: data, Name: "a.txt"})
			wantArchiveError(t, err, "expands beyond 8 bytes")
			// Every truncation must fail or succeed, never panic or hang.
			for n := range data {
				_, _ = archiveCall(t, ArchiveLimits{}, callArchiveRead, archiveRequest{Data: data[:n], Name: "dir/b.srt"})
			}
			corrupt := bytes.Clone(data)
			if i := bytes.Index(corrupt, []byte("hello")); i >= 0 {
				corrupt[i] = 'j'
				_, err = archiveCall(t, ArchiveLimits{}, callArchiveRead, archiveRequest{Data: corrupt, Name: "a.txt"})
				wantArchiveError(t, err, "")
			}
		})
	}
}

func TestArchiveRefusals(t *testing.T) {
	zipData := zipOf(t, "a.txt", "hello")
	encryptedZip := bytes.Clone(zipData)
	encryptedZip[bytes.Index(encryptedZip, []byte("PK\x01\x02"))+8] |= 1
	for _, tc := range []struct {
		name, want string
		req        archiveRequest
	}{
		{"encrypted zip", "password-protected", archiveRequest{Data: encryptedZip}},
		{"encrypted rar", "password-protected", archiveRequest{Data: archiveFixture(t, "encrypted.rar")}},
		{"encrypted 7z", "password-protected", archiveRequest{Data: archiveFixture(t, "encrypted.7z")}},
		{"unknown format", "unsupported archive format", archiveRequest{Data: []byte("plain text")}},
		{"unknown named format", "unsupported archive format", archiveRequest{Data: zipData, Format: "tar"}},
		{"mismatched format", "invalid rar", archiveRequest{Data: zipData, Format: "rar"}},
		{"7z entry count in header", "more than 1000 entries", archiveRequest{Data: sevenZipWithHeader(0x01, 0x05, 0xf0, 0xff, 0xff, 0xff, 0xff)}},
		{"7z dictionary", "window exceeds", archiveRequest{Data: sevenZipWithHeader(
			0x01, 0x04, 0x07, 0x0b, 0x01, 0x00, 0x01, 0x23, 0x03, 0x01, 0x01, 0x05, 0x5d, 0xff, 0xff, 0xff, 0xff)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := archiveCall(t, ArchiveLimits{}, callArchiveList, tc.req)
			wantArchiveError(t, err, tc.want)
		})
	}
	if _, err := archiveCall(t, ArchiveLimits{}, callArchiveList, archiveRequest{Data: zipData, Format: "zip"}); err != nil {
		t.Fatal(err)
	}
}

// sevenZipWithHeader builds an archive that is only a (possibly hostile)
// header. The checksums are not checked before the header is.
func sevenZipWithHeader(header ...byte) []byte {
	data := append([]byte("7z\xbc\xaf\x27\x1c\x00\x04"), make([]byte, szSignatureLen-8)...)
	binary.LittleEndian.PutUint64(data[20:], uint64(len(header)))
	return append(data, header...)
}

// A forged size in the directory must not let more than the cap through.
func TestArchiveLyingSize(t *testing.T) {
	data := zipOf(t, "a.txt", strings.Repeat("x", 100))
	central := bytes.Index(data, []byte("PK\x01\x02"))
	binary.LittleEndian.PutUint32(data[central+24:], 1)
	_, err := archiveCall(t, ArchiveLimits{MaxBytes: 50}, callArchiveRead, archiveRequest{Data: data, Name: "a.txt"})
	wantArchiveError(t, err, "")
}
