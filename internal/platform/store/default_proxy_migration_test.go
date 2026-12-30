package store

import (
	"slices"
	"testing"
)

func TestDefaultProxyKindsUpgrade(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, state := t.Context(), t.TempDir()
		db, closeDB := openBeforeVersion(t, config, state, "20261230460000")
		_, err := db.ExecContext(ctx, `INSERT INTO egress_proxies (id, name, kind, url, is_default)
			VALUES ('legacy', 'Legacy default', 'http', 'http://proxy.invalid', true)`)
		closeErr := closeDB()
		if err != nil {
			t.Fatal(err)
		}
		if closeErr != nil {
			t.Fatal(closeErr)
		}
		upgraded, err := OpenConfigured(ctx, state, config, BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer upgraded.Close()
		proxy, err := upgraded.Catalog.EgressProxy.Get(ctx, "legacy")
		if err != nil {
			t.Fatal(err)
		}
		if !proxy.IsDefault || !slices.Equal(proxy.DefaultKinds, []string{"trackers"}) {
			t.Fatalf("existing default proxy was not migrated to trackers only: %v", proxy.DefaultKinds)
		}
	})
}
