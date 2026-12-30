package placement

import (
	"io"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestWitnessReadsContentOnlyToRevalidateChangedIdentity(t *testing.T) {
	var bytesRead int64
	payload := "verified payload"
	count := func() (Fingerprint, error) {
		reader := strings.NewReader(payload)
		got, err := copyFingerprint(t.Context(), io.Discard, reader)
		bytesRead += int64(len(payload) - reader.Len())
		return got, err
	}
	fingerprint, err := count()
	if err != nil {
		t.Fatal(err)
	}
	bytesRead = 0
	witness := model.FileWitness{Key: "before", ModifiedNS: 123, Size: int64(len(payload))}
	current := witness
	if err := verifyWitness(current, Fingerprint{Size: fingerprint.Size}, &witness, true, count); err != nil || bytesRead != 0 {
		t.Fatalf("unchanged rename read %d bytes: %v", bytesRead, err)
	}
	current.Key = "after"
	for range 3 {
		if err := verifyWitness(current, fingerprint, &witness, false, count); err != nil {
			t.Fatal(err)
		}
	}
	if bytesRead != int64(len(payload)) {
		t.Fatalf("changed witness read %d bytes, want %d", bytesRead, len(payload))
	}
}
