package rtorrent

import (
	"strings"
	"testing"
)

// Each script is an exhaustive allowlist: the fixture rejects any load,
// unexpected getter, wrong target, or further call after a failed comparison.
func checkReceiptPolls(t *testing.T, r Receipt) {
	t.Helper()
	hash := strings.ToUpper(r.Hash)
	reads := func() []exchange {
		return []exchange{
			{"d.custom1", hash, reply("<string>" + r.Marker + "</string>"), 200},
			{"d.hash", hash, reply("<string>" + hash + "</string>"), 200},
			{"d.directory_base", hash, reply("<string>" + r.AttemptDir + "</string>"), 200},
			{"d.state", hash, reply("<int>1</int>"), 200},
			{"d.is_active", hash, reply("<int>0</int>"), 200},
			{"d.hashing_failed", hash, reply("<int>0</int>"), 200},
			{"d.message", hash, reply("<string/>"), 200},
			{"d.custom1", hash, reply("<string>" + r.Marker + "</string>"), 200},
		}
	}
	for _, tc := range []struct {
		name     string
		index    int
		response string
		err      error
	}{
		{"confirmed twice", -1, "", nil},
		{"missing target", 0, absentFault, ErrRejected},
		{"wrong hash", 1, reply("<string>" + strings.Repeat("0", 40) + "</string>"), ErrReceiptMismatch},
		{"missing path", 2, absentFault, ErrRejected},
		{"different path", 2, reply("<string>" + r.AttemptDir + "/other</string>"), ErrReceiptMismatch},
		{"different nonce", 0, reply("<string>" + r.Marker + "A</string>"), ErrReceiptMismatch},
		{"marker changed during poll", 7, reply("<string/>"), ErrReceiptMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := reads()
			if tc.err != nil {
				steps[tc.index].response = tc.response
				steps = steps[:tc.index+1]
			} else {
				steps = append(steps, reads()...)
			}
			c, err := Connect(t.Context(), gateway(t, append([]exchange{version, help}, steps...)...), "fixture", "synthetic")
			if err != nil {
				t.Fatal(err)
			}
			defer c.CloseIdleConnections()
			want := ReceiptObservation{Hash: r.Hash, Marker: r.Marker, AttemptDir: r.AttemptDir, Started: true}
			for i := 0; i < 2; i++ {
				got, err := c.ObserveReceipt(t.Context(), r)
				if err != tc.err {
					t.Fatalf("poll error = %v, want %v", err, tc.err)
				}
				if err != nil {
					if got != (ReceiptObservation{}) {
						t.Fatal("partial observation")
					}
					break
				}
				if got != want {
					t.Fatal("incorrect confirmed observation")
				}
			}
		})
	}
}

func TestInvalidReceiptBeforeIO(t *testing.T) {
	good := Receipt{Hash: fixtureHash, Marker: "bonnyread-" + testAttempt + "-" + strings.Repeat("A", 26), AttemptDir: testRoot + "/" + testAttempt}
	c := new(Client)
	for _, r := range []Receipt{{}, {Hash: "bad", Marker: good.Marker, AttemptDir: good.AttemptDir},
		{Hash: good.Hash, Marker: good.Marker, AttemptDir: testRoot + "/../" + testAttempt},
		{Hash: good.Hash, Marker: "bonnyread-" + testAttempt + "-", AttemptDir: good.AttemptDir},
		{Hash: good.Hash, Marker: "bonnyread-" + testAttempt + "-A", AttemptDir: good.AttemptDir},
	} {
		if got, err := c.ObserveReceipt(t.Context(), r); got != (ReceiptObservation{}) || err != ErrConfig {
			t.Fatalf("invalid receipt: %v", err)
		}
	}
}
