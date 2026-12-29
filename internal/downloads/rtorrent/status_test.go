package rtorrent

import (
	"context"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

// Independent wire script for v0.9.8 command_download.cc and rpc/xmlrpc.cc.
// The shared gateway checks method order, exact uppercase hash and request count.
func observedTorrent() []exchange {
	hash := strings.ToUpper(fixtureHash)
	return []exchange{
		{"d.is_meta", hash, reply("<i4>0</i4>"), 200},
		{"d.directory", hash, reply("<string>/data/job</string>"), 200},
		{"d.base_path", hash, reply("<string>/data/job/item</string>"), 200},
		{"d.state", hash, reply("<i4>1</i4>"), 200},
		{"d.is_active", hash, reply("<i4>1</i4>"), 200},
		{"d.is_private", hash, reply("<i8>1</i8>"), 200},
		{"d.completed_bytes", hash, reply("<i8>5000000000</i8>"), 200},
		{"d.size_bytes", hash, reply("<i8>5000000000</i8>"), 200},
		{"d.complete", hash, reply("<i8>1</i8>"), 200},
		{"d.is_hash_checking", hash, reply("<i4>0</i4>"), 200},
		{"d.hashing_failed", hash, reply("<i4>0</i4>"), 200},
		{"d.message", hash, reply("<string/>"), 200},
	}
}

func readFixture(t *testing.T, steps []exchange) (Observation, error) {
	t.Helper()
	c, err := Connect(t.Context(), gateway(t, append([]exchange{version, help}, steps...)...), "fixture", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseIdleConnections()
	if _, err := c.Observe(t.Context(), fixtureHash+":f0"); err != ErrHash {
		t.Fatal("invalid target accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Observe(ctx, fixtureHash); err != context.Canceled {
		t.Fatal(err)
	}
	return c.Observe(t.Context(), fixtureHash)
}

func TestObservations(t *testing.T) {
	want := Observation{SavePath: "/data/job", ContentPath: "/data/job/item", Started: true, Active: true, Complete: true, Private: true, CompletedBytes: 5000000000, SizeBytes: 5000000000}
	if got, err := readFixture(t, observedTorrent()); got != want || err != nil {
		t.Fatalf("complete: %+v, %v", got, err)
	}

	steps := observedTorrent()
	for i, step := range steps {
		switch step.method {
		case "d.base_path":
			steps[i].response = reply("<string>/data/job</string>")
		case "d.is_private", "d.state", "d.is_active":
			steps[i].response = reply("<int>0</int>")
		case "d.is_hash_checking":
			steps[i].response = reply("<int>1</int>")
		}
	}
	want.ContentPath = want.SavePath
	want.Started, want.Active, want.Complete, want.Private, want.Checking = false, false, false, false, true
	if got, err := readFixture(t, steps); got != want || err != nil {
		t.Fatalf("stopped, checking: %+v, %v", got, err)
	}

	for i, step := range steps {
		switch step.method {
		case "d.completed_bytes":
			steps[i].response = reply("<i8>123</i8>")
		case "d.complete", "d.is_hash_checking":
			steps[i].response = reply("<int>0</int>")
		}
	}
	want.Checking, want.CompletedBytes = false, 123
	if got, err := readFixture(t, steps); got != want || err != nil {
		t.Fatalf("partial: %+v, %v", got, err)
	}
}

func TestNoPartialObservation(t *testing.T) {
	for _, tc := range []struct {
		name, method, scalar string
		err                  error
		finish               bool
	}{
		{"metadata", "d.is_meta", "<int>1</int>", ErrMetadata, false},
		{"empty path while active", "d.base_path", "<string/>", ErrResponse, true},
		{"unclean path", "d.directory", "<string>/x/../data</string>", ErrResponse, false},
		{"different root", "d.base_path", "<string>/data/job2/file</string>", ErrResponse, true},
		{"bad state", "d.state", "<i4>2</i4>", ErrResponse, false},
		{"missing privacy", "d.is_private", "", ErrRejected, false},
		{"narrowed bytes", "d.completed_bytes", "<int>200</int>", ErrResponse, false},
		{"negative bytes", "d.completed_bytes", "<i8>-1</i8>", ErrResponse, false},
		{"overflow", "d.size_bytes", "<i8>9223372036854775808</i8>", ErrResponse, false},
		{"inconsistent completion", "d.completed_bytes", "<i8>0</i8>", ErrResponse, true},
		{"hash failed", "d.hashing_failed", "<int>1</int>", ErrTorrent, false},
		{"late fault", "d.message", "", ErrRejected, false},
		{"daemon diagnostic", "d.message", "<string>fixture error</string>", ErrTorrent, false},
		{"oversize", "d.message", "<string>" + strings.Repeat("x", maxReply) + "</string>", httpx.ErrResponseTooLarge, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := observedTorrent()
			for i, step := range steps {
				if step.method != tc.method {
					continue
				}
				steps[i].response = reply(tc.scalar)
				if tc.scalar == "" {
					steps[i].response = "<methodResponse><fault><value><struct/></value></fault></methodResponse>"
				}
				if !tc.finish {
					steps = steps[:i+1]
				}
				break
			}
			if got, err := readFixture(t, steps); got != (Observation{}) || err != tc.err {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}

func TestObservePausedMultiFileWithoutFrozenPath(t *testing.T) {
	for _, multi := range []bool{true, false} {
		t.Run(map[bool]string{true: "multi", false: "single"}[multi], func(t *testing.T) {
			steps := observedTorrent()
			for i, step := range steps {
				switch step.method {
				case "d.base_path":
					steps[i].response = reply("<string></string>")
				case "d.state", "d.is_active", "d.complete":
					steps[i].response = reply("<i4>0</i4>")
				case "d.completed_bytes":
					steps[i].response = reply("<i8>0</i8>")
				}
			}
			flag := "<i4>0</i4>"
			if multi {
				flag = "<i4>1</i4>"
			}
			steps = append(steps, exchange{"d.is_multi_file", strings.ToUpper(fixtureHash), reply(flag), 200})
			got, err := readFixture(t, steps)
			if !multi {
				if got != (Observation{}) || err != ErrResponse {
					t.Fatalf("single-file observation = %+v, %v", got, err)
				}
				return
			}
			want := Observation{SavePath: "/data/job", ContentPath: "/data/job", Private: true, SizeBytes: 5000000000}
			if got != want || err != nil {
				t.Fatalf("multi-file observation = %+v, %v", got, err)
			}
		})
	}
}
