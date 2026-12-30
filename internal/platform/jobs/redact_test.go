package jobs

import (
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/riverqueue/river/rivertype"
)

func TestLastErrorRedactsClientSecrets(t *testing.T) {
	const known = "synthetic-registered-credential"
	metrics.Secrets.Add(known)
	job := &rivertype.JobRow{Errors: []rivertype.AttemptError{
		{Error: "earlier error"},
		{Error: `client refused https://synthetic-user:synthetic-password@tracker.invalid/api?apikey=tracker-secret "api_key":"json-secret" Authorization: Bearer token-secret passkey=fixture-passkey ` + known,
			Trace: "private stack"},
	}}
	last := LastError(job)
	for _, secret := range []string{known, "synthetic-user", "synthetic-password", "tracker-secret",
		"json-secret", "token-secret", "fixture-passkey", "private stack", "earlier error"} {
		if strings.Contains(last, secret) {
			t.Errorf("last error exposed %s", secret)
		}
	}
	if !strings.HasPrefix(last, "client refused") {
		t.Fatalf("lost useful error context: %q", last)
	}
}
