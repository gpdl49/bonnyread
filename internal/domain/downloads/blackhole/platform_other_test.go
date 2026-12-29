//go:build !darwin && !linux

package blackhole

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestUnsupportedPlatformFailsClosed(t *testing.T) {
	open := func() *os.Root {
		t.Helper()
		root, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { root.Close() })
		return root
	}
	roots := Roots{Watch: open(), Completed: open()}
	id := uuid.New()
	payload := strings.NewReader("torrent")
	if ref, err := Publish(roots.Watch, id, payload); ref != "" || !errors.Is(err, ErrUnsupportedPlatform) || payload.Len() != len("torrent") {
		t.Fatal(ref, err, payload.Len())
	}
	if obs, err := Observe(roots.Completed, id, time.Now(), time.Minute, Observation{}); obs.Ready || obs.Entry != "" || !errors.Is(err, ErrUnsupportedPlatform) {
		t.Fatal(obs, err)
	}
	if record, err := Submit(t.Context(), nil, roots, id, []byte("torrent"), time.Minute); record.Phase != "" || !errors.Is(err, ErrUnsupportedPlatform) {
		t.Fatal(record.Phase, err)
	}
	intent := Record{ID: id, Settle: time.Minute, Phase: Intent}
	if record, err := intent.Reconcile(roots); record.Phase != Indeterminate || !errors.Is(err, ErrUnsupportedPlatform) {
		t.Fatal(record.Phase, err)
	}
	intent.Phase = Published
	if _, entry, err := intent.Poll(roots, time.Now()); entry != "" || !errors.Is(err, ErrUnsupportedPlatform) {
		t.Fatal(entry, err)
	}
	entries, err := os.ReadDir(roots.Watch.Name())
	if err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}
