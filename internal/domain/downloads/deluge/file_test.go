package deluge

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/metainfo"
)

// Produce a synthetic private single-file torrent, including a binary piece
// digest and a tracker credential that must stay inside the metainfo payload.
func privateMetainfo(comment string) ([]byte, string) {
	piece := sha1.Sum([]byte("x"))
	info := fmt.Sprintf("d6:lengthi1e4:name1:x12:piece lengthi16384e6:pieces20:%s7:privatei1ee", piece[:])
	tracker := "https://tracker.invalid/announce/fixture-passkey"
	data := fmt.Sprintf("d8:announce%d:%s7:comment%d:%s4:info%se", len(tracker), tracker, len(comment), comment, info)
	return []byte(data), fmt.Sprintf("%x", sha1.Sum([]byte(info)))
}

func fileStep(data []byte, id string) step {
	return step{method: "core.add_torrent_file", params: fmt.Sprintf(`["release.torrent","%s",{"add_paused":true}]`, base64.StdEncoding.EncodeToString(data)), result: fmt.Sprintf("%q", id)}
}

func TestOriginalFileAdd(t *testing.T) {
	data, id := privateMetainfo("")
	probe := lookup
	probe.params = strings.ReplaceAll(probe.params, hash, id)
	file := fileStep(data, id)
	found := probe
	found.result = fmt.Sprintf(`{%q:{"name":"x","state":"Paused"}}`, id)
	s := session(t, probe, file, found)
	got, err := s.AddFilePaused(t.Context(), data, strings.ToUpper(id))
	if err != nil || got != id {
		t.Fatalf("add = %q, %v", got, err)
	}
	got, err = s.AddFilePaused(t.Context(), data, id)
	if err != ErrDuplicate || got != "" {
		t.Fatalf("duplicate = %q, %v", got, err)
	}
}

func TestFileAddUnknown(t *testing.T) {
	data, id := privateMetainfo("")
	probe := lookup
	probe.params = strings.ReplaceAll(probe.params, hash, id)
	for _, tc := range []struct {
		name, result, fault string
		drop                bool
	}{
		{"wrong hash", fmt.Sprintf("%q", hash), "", false},
		{"bad hash", `"not-an-info-hash"`, "", false},
		{"null", "null", "", false},
		{"rpc error", "null", `{"code":4,"message":"duplicate fixture-password fixture-cookie fixture-passkey"}`, false},
		{"lost reply", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
			defer slog.SetDefault(previous)
			file := fileStep(data, id)
			file.result, file.fault, file.dropReply = tc.result, tc.fault, tc.drop
			s := session(t, probe, file)
			got, err := s.AddFilePaused(t.Context(), data, id)
			if got != "" || !errors.Is(err, ErrUnknown) || errors.Is(err, ErrDuplicate) {
				t.Fatal("unsafe add outcome")
			}
			for _, secret := range []string{password, sessionID, "fixture-passkey", base64.StdEncoding.EncodeToString(data)} {
				if strings.Contains(logs.String(), secret) || strings.Contains(err.Error(), secret) {
					t.Fatal("credential or payload in diagnostics")
				}
			}
		})
	}
}

func TestFileAddBounds(t *testing.T) {
	data, id := privateMetainfo("")
	// Expanding an empty comment to six digits also grows its length prefix by five.
	data, _ = privateMetainfo(strings.Repeat("x", MaxTorrentFileBytes-len(data)-5))
	if len(data) != MaxTorrentFileBytes {
		t.Fatal("fixture is not at raw input limit")
	}
	s := session(t, fileStep(data, id))
	for _, invalid := range [][]byte{nil, append(bytes.Clone(data), 0)} {
		if got, err := s.AddFilePaused(t.Context(), invalid, ""); err != ErrConfig || got != "" {
			t.Fatal("accepted invalid size")
		}
	}
	if _, err := s.AddFilePaused(t.Context(), data, "bad"); err != ErrConfig {
		t.Fatal("accepted invalid expected hash")
	}
	if got, err := s.AddFilePaused(t.Context(), data, ""); err != nil || got != id {
		t.Fatalf("at limit = %q, %v", got, err)
	}
}

// The fixture permits login only. Even a duplicate lookup is an unexpected RPC.
func TestFileAddRefusesBeforeLookup(t *testing.T) {
	data, id := privateMetainfo("")
	s := session(t)
	for _, tc := range []struct {
		name  string
		data  []byte
		hash  string
		cause error
	}{
		{"mismatch", data, hash, metainfo.ErrMismatch},
		{"truncated", data[:len(data)-1], id, metainfo.ErrInvalid},
		{"ambiguous privacy", bytes.Replace(data, []byte("7:privatei1e"), []byte("7:privatei0e7:privatei1e"), 1), id, metainfo.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.AddFilePaused(t.Context(), tc.data, tc.hash)
			if got != "" || !errors.Is(err, ErrConfig) || !errors.Is(err, tc.cause) || errors.Is(err, ErrUnknown) {
				t.Fatalf("unexpected refusal: id=%q err=%v", got, err)
			}
		})
	}
}
