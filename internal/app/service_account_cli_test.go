package app

import (
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

// The Helm post-install hook registers a chart-generated Metrics scraper key
// (DEP-060, IAM-074); scrapes with it must pass /metrics and /metrics/cluster.
func TestProvisionServiceAccountKey(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			h := openIdentityApp(t, func(config *Config) {
				if engine == "postgres" {
					config.Database = store.PostgreSQL(storetest.PostgresDSN(t))
				}
			})
			ctx := t.Context()
			supplied := "brk_abcdefghij234567_" + strings.Repeat("A", 43)
			first, err := identity.ProvisionServiceAccountKey(ctx, h.core.auditTransact, "Metrics scraper", "metrics", supplied)
			if err != nil || !first.Created || first.Secret != supplied {
				t.Fatalf("first registration: %+v, %v", first, err)
			}
			again, err := identity.ProvisionServiceAccountKey(ctx, h.core.auditTransact, "Metrics scraper", "metrics", supplied)
			if err != nil || again.Created {
				t.Fatalf("repeated registration must be a no-op: %+v, %v", again, err)
			}
			for _, route := range []string{"/metrics", "/metrics/cluster"} {
				if w := h.send("GET", route, "", bearer(supplied)); w.Code != 200 {
					t.Fatalf("GET %s with the scraper key = %d %s", route, w.Code, w.Body)
				}
			}
			// The key grants nothing beyond metrics:read.
			h.expect(h.send("GET", "/api/v1/users", "", bearer(supplied)), 403, "forbidden")

			other := "brk_abcdefghij234567_" + strings.Repeat("B", 43)
			if _, err := identity.ProvisionServiceAccountKey(ctx, h.core.auditTransact, "Metrics scraper", "metrics", other); err == nil {
				t.Fatal("accepted a different secret for an existing key ID")
			}
			generated, err := identity.ProvisionServiceAccountKey(ctx, h.core.auditTransact, "Metrics scraper", "metrics", "")
			if err != nil || !generated.Created || !strings.HasPrefix(generated.Secret, "brk_") {
				t.Fatalf("generated key: %+v, %v", generated, err)
			}
			if w := h.send("GET", "/metrics", "", bearer(generated.Secret)); w.Code != 200 {
				t.Fatalf("GET /metrics with a generated key = %d", w.Code)
			}
			if _, err := identity.ProvisionServiceAccountKey(ctx, h.core.auditTransact, "fixture-owner", "metrics", ""); err == nil {
				t.Fatal("reused a human account as a service account")
			}
			if _, err := identity.ProvisionServiceAccountKey(ctx, h.core.auditTransact, "Automation", "nope", ""); err == nil {
				t.Fatal("accepted an unknown preset")
			}
		})
	}
}
