package metainfo

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	bt "github.com/autobrr/go-torrent/metainfo"
)

const fields = "6:lengthi1e4:name1:x12:piece lengthi1e6:pieces20:01234567890123456789"
const plainHash = "7081531497116b79344164a83958b84978b6fb09"

func torrent(info string) string { return "d4:info" + info + "e" }

func TestOriginalBytesAndPrivacy(t *testing.T) {
	for _, tc := range []struct {
		extra, hash       string
		declared, private bool
	}{
		{"", plainHash, false, false},
		{"7:privatei0e", "7793d06ae0aa519059177b1d688d8ac468495011", true, false},
		{"7:privatei1e6:source3:ex!", "1093cc6cf9b2c15842e39d8491295c81ca94e521", true, true},
	} {
		info := "d" + fields + tc.extra + "e"
		for _, payload := range []string{torrent(info), "d8:announce18:https://t.invalid/7:comment2:\xff\x004:info" + info + "e"} {
			b := []byte(payload)
			got, err := Read(bytes.NewReader(b), strings.ToUpper(tc.hash))
			if err != nil || got.Hash != tc.hash || (got.Private != nil) != tc.declared || (got.Private != nil && *got.Private != tc.private) {
				t.Fatalf("identity or privacy mismatch: %v", err)
			}
			b[0] = 'X'
			if !bytes.Equal(got.Bytes, []byte(payload)) {
				t.Fatal("original bytes lost or aliased")
			}
		}
	}
}

func TestReject(t *testing.T) {
	info := "d" + fields + "e"
	for name, input := range map[string]string{
		"empty": "", "trailing": torrent(info) + "e", "truncated": torrent(info)[:20], "missing info": "de",
		"duplicate info":         "d4:info" + info + "4:info" + info + "e",
		"duplicate privacy":      torrent("d" + fields + "7:privatei0e7:privatei1ee"),
		"bad privacy":            torrent("d" + fields + "7:privatei2ee"),
		"unsorted":               torrent("d4:name1:x" + fields + "e"),
		"missing layout":         torrent(strings.Replace(info, "6:lengthi1e", "", 1)),
		"conflicting layouts":    torrent("d5:filesle" + fields + "e"),
		"piece count":            torrent(strings.Replace(info, "lengthi1e", "lengthi2e", 1)),
		"hybrid":                 torrent(strings.Replace(info, "4:name", "12:meta versioni2e4:name", 1)),
		"advertised huge string": "d4:info999999999:",
		"deep nesting":           "d1:a" + strings.Repeat("l", 33) + strings.Repeat("e", 33) + "4:info" + info + "e",
	} {
		t.Run(name, func(t *testing.T) { assertFailure(t, strings.NewReader(input), plainHash, ErrInvalid) })
	}
	assertFailure(t, strings.NewReader(torrent(info)), strings.Repeat("0", 40), ErrMismatch)
	assertFailure(t, iotest.ErrReader(io.ErrUnexpectedEOF), "short", ErrExpected)
	assertFailure(t, iotest.ErrReader(io.ErrUnexpectedEOF), plainHash, ErrRead)
}

func assertFailure(t *testing.T, r io.Reader, h string, want error) {
	t.Helper()
	got, err := Read(r, h)
	if err != want || got.Bytes != nil || got.Hash != "" || got.Private != nil {
		t.Fatalf("expected empty result and %v; got %v", want, err)
	}
}

func TestMultifile(t *testing.T) {
	const entry = "d6:lengthi1e4:pathl1:xee"
	const suffix = "4:name1:x12:piece lengthi1e6:pieces20:01234567890123456789e"
	info := "d5:filesl" + entry + "e" + suffix
	want := bt.HashBytes([]byte(info)).HexString()
	if _, err := Read(strings.NewReader(torrent(info)), want); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"de", "d6:lengthi-1e4:pathl1:xee", "d6:lengthi1e4:pathlee", "d6:lengthi9223372036854775807e4:pathl1:yee" + entry} {
		assertFailure(t, strings.NewReader(torrent("d5:filesl"+bad+"e"+suffix)), want, ErrInvalid)
	}
}

func TestReadLimit(t *testing.T) {
	info := "d" + fields + "e"
	prefix := "d7:comment"
	suffix := "4:info" + info + "e"
	n := MaxBytes - len(prefix) - len(suffix) - len("000000:")
	payload := fmt.Sprintf("%s%d:%s%s", prefix, n, strings.Repeat("x", n), suffix)
	if len(payload) != MaxBytes {
		t.Fatal("fixture size")
	}
	got, err := Read(strings.NewReader(payload), plainHash)
	if err != nil || len(got.Bytes) != MaxBytes {
		t.Fatalf("at limit: %v", err)
	}
	r := strings.NewReader(payload + "xy")
	assertFailure(t, r, plainHash, ErrSize)
	if r.Len() != 1 {
		t.Fatal("read beyond limit plus one")
	}
}

// The metainfo library tolerates these forms in isolation. The preflight
// decoder must enforce the same canonical envelope and depth throughout.
func TestStrictEnvelope(t *testing.T) {
	info := "d" + fields + "e"
	for _, suffix := range []string{" ", "\x00", "de"} {
		assertFailure(t, strings.NewReader(torrent(info)+suffix), plainHash, ErrInvalid)
	}
	for _, input := range []string{
		"d04:info" + info + "e",
		torrent(strings.Replace(info, "i1e", "i01e", 1)),
		"d1:ad1:x0:1:x0:e4:info" + info + "e",
	} {
		assertFailure(t, strings.NewReader(input), plainHash, ErrInvalid)
	}
	envelope := func(lists int) string {
		return "d1:a" + strings.Repeat("l", lists) + strings.Repeat("e", lists) + "4:info" + info + "e"
	}
	if _, err := Read(strings.NewReader(envelope(31)), plainHash); err != nil {
		t.Fatalf("depth 32: %v", err)
	}
	assertFailure(t, strings.NewReader(envelope(32)), plainHash, ErrInvalid)
}

func TestIdentify(t *testing.T) {
	payload := torrent("d" + fields + "e")
	got, err := Identify(strings.NewReader(payload))
	if err != nil || got.Hash != plainHash || got.Private != nil {
		t.Fatalf("Identify = %+v, %v", got, err)
	}
	if _, err := Identify(strings.NewReader("d4:infoi1ee")); err != ErrInvalid {
		t.Fatalf("invalid metainfo = %v", err)
	}
	if _, err := Identify(nil); err != ErrRead {
		t.Fatalf("nil reader = %v", err)
	}
}

func TestMagnetHash(t *testing.T) {
	for uri, want := range map[string]string{
		"magnet:?xt=urn:btih:" + plainHash:                                 plainHash,
		"magnet:?xt=urn:btih:" + strings.ToUpper(plainHash) + "&tr=x":      plainHash,
		"magnet:?xt=urn:btih:OCAVGFEXCFVXSNCBMSUDSWFYJF4LN6YJ":             plainHash,
		"magnet:?xt=urn:btih:" + plainHash + "&xt=urn:btih:" + plainHash:   plainHash,
		"magnet:?xt=urn:btih:" + plainHash + "&xt=urn:btmh:1220aaaa":       plainHash,
		"magnet:?xt=urn:btih:" + plainHash + "&xt=urn:btih:" + otherHash(): "",
		"magnet:?xt=urn:btih:xyz":                                          "",
		"magnet:?dn=movie":                                                 "",
		"https://example.invalid/?xt=urn:btih:" + plainHash:                "",
	} {
		got, ok := MagnetHash(uri)
		if got != want || ok != (want != "") {
			t.Errorf("MagnetHash(%q) = %q, %v", uri, got, ok)
		}
	}
}

func otherHash() string { return strings.Repeat("a", 40) }
