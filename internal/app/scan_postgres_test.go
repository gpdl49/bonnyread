package app

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestPostgresWatcherLeasesSpreadAndWake(t *testing.T) {
	db := store.PostgreSQL(storetest.PostgresDSN(t))
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	oldFollow, oldTTL := scanLeaseFollow, scanLeaseTTL
	scanLeaseFollow, scanLeaseTTL = time.Hour, 6*time.Second
	t.Cleanup(func() { scanLeaseFollow, scanLeaseTTL = oldFollow, oldTTL })

	cfg := rootFolderTestConfig(t, false)
	cfg.Database = db
	open := func(id string) *App {
		t.Helper()
		cfg.NodeID, cfg.StateDir = id, t.TempDir()
		node, err := Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := node.Close(); err != nil {
				t.Error(err)
			}
		})
		return node
	}
	a, b, c := open("spread-a"), open("spread-b"), open("spread-c")
	createRoot := func(writer *App) gen.RootFolderResource {
		t.Helper()
		readOnly := true
		path, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		root, err := writer.CreateRootFolder(ctx, gen.RootFolderCreateInput{
			Path: path, Kind: gen.RootFolderCreateMovie, ReadOnly: &readOnly,
		})
		if err != nil {
			t.Fatal(err)
		}
		return root
	}
	// Bootstrap already created the default root.
	for range 5 {
		createRoot(a)
	}
	counts := func(wantA, wantB, wantC int) bool {
		var got [3]int
		err := a.store.State.DB.QueryRowContext(ctx, `SELECT
			count(*) FILTER (WHERE holder_node = 'spread-a'),
			count(*) FILTER (WHERE holder_node = 'spread-b'),
			count(*) FILTER (WHERE holder_node = 'spread-c')
			FROM leases WHERE id LIKE 'watch:%'
				AND expires_at_ms >= extract(epoch FROM clock_timestamp()) * 1000`).
			Scan(&got[0], &got[1], &got[2])
		if err != nil {
			t.Fatal(err)
		}
		return got == [3]int{wantA, wantB, wantC}
	}
	await := func(label string, condition func() bool) {
		t.Helper()
		tick := time.NewTicker(25 * time.Millisecond)
		defer tick.Stop()
		timeout := time.NewTimer(8 * time.Second)
		defer timeout.Stop()
		for !condition() {
			select {
			case <-tick.C:
			case <-timeout.C:
				t.Fatal(label)
			}
		}
	}
	a.startScans(ctx)
	await("one node did not acquire six leases", func() bool { return counts(6, 0, 0) })
	b.startScans(ctx)
	c.startScans(ctx)
	await("six leases did not rebalance to two per node", func() bool { return counts(2, 2, 2) })

	// B and C are already running. Stop A's watchers so a root created
	// through A can only be discovered by a remote watcher.
	a.stopScans()
	await("release did not wake both followers before their polling interval", func() bool { return counts(0, 3, 3) })
	added := createRoot(a)
	await("remote watchers did not discover the seventh root before their five-minute poll", func() bool {
		owner, live, _ := a.scans.LeaseHolder(ctx, libraryscan.LeaseName(added.Id))
		return owner != "spread-a" && live
	})
	if !counts(0, 4, 3) && !counts(0, 3, 4) {
		t.Error("expected four leases on one peer and three on the other")
	}
}
