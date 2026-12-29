package logging

import (
	"fmt"
	"io"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/metrics"
)

func BenchmarkLogRecord(b *testing.B) {
	metrics.Secrets.Add("benchmark configured secret")
	for _, terminal := range []bool{false, true} {
		b.Run(fmt.Sprintf("terminal=%t", terminal), func(b *testing.B) {
			logger := New(io.Discard, terminal, "worker-1", nil)
			ctx := WithUserID(WithRequestID(b.Context(), "request-42"), "user-42")
			err := fmt.Errorf("GET %s returned %w", "https://tracker.invalid/announce?passkey=fixture", io.EOF)
			b.ReportAllocs()
			for b.Loop() {
				logger.WarnContext(ctx, "download request failed", "client", "fixture", "error", err)
			}
		})
	}
}
