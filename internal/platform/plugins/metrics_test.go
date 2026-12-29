package plugins

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series/seriestest"
	"github.com/gpdl49/bonnyread/internal/platform/telemetry"
)

// TestPluginCallMetricsAndSpans checks that each export call records
// bonnyread_plugin_calls_total, its duration and traps (PLT-096), and a span
// when tracing is on (PLT-104).
func TestPluginCallMetricsAndSpans(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	defer provider.Shutdown(context.Background())
	defer telemetry.UseProvider(provider)()

	host, err := NewHost(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	plugin := loadGuest(t, host, buildGuest(t), Config{Timeout: time.Second})
	i := newInstance(t, plugin)
	id := i.env.Manifest.ID
	count := func(export, outcome string) float64 {
		return seriestest.Value("bonnyread_plugin_calls_total", map[string]string{"plugin": id, "export": export, "outcome": outcome})
	}
	ok, guest, trap := count("bonny_search", series.PluginOK), count("bonny_reject", series.PluginGuestError), count("bonny_trap", series.PluginTrap)
	traps := seriestest.Value("bonnyread_plugin_traps_total", map[string]string{"plugin": id})
	durations := seriestest.Value("bonnyread_plugin_call_duration_seconds", map[string]string{"plugin": id, "export": "bonny_search"})

	if _, err := i.Call(t.Context(), "bonny_search", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := i.Call(t.Context(), "bonny_reject", json.RawMessage(`{}`)); err == nil {
		t.Fatal("bonny_reject succeeded")
	}
	if _, err := i.Call(t.Context(), "bonny_trap", json.RawMessage(`{}`)); err == nil {
		t.Fatal("bonny_trap succeeded")
	}
	if count("bonny_search", series.PluginOK) != ok+1 || count("bonny_reject", series.PluginGuestError) != guest+1 ||
		count("bonny_trap", series.PluginTrap) != trap+1 {
		t.Fatal("plug-in call counters did not advance by outcome")
	}
	if seriestest.Value("bonnyread_plugin_traps_total", map[string]string{"plugin": id}) != traps+1 {
		t.Fatal("the trap was not counted")
	}
	if seriestest.Value("bonnyread_plugin_call_duration_seconds", map[string]string{"plugin": id, "export": "bonny_search"}) != durations+1 {
		t.Fatal("the call duration was not observed")
	}
	outcomes := map[string]string{}
	for _, span := range exporter.GetSpans() {
		if span.Name != "plugin.call" {
			continue
		}
		attrs := map[string]string{}
		for _, attr := range span.Attributes {
			attrs[string(attr.Key)] = attr.Value.AsString()
		}
		outcomes[attrs["plugin.operation"]] = attrs["plugin.outcome"]
	}
	if outcomes["bonny_search"] != series.PluginOK || outcomes["bonny_reject"] != series.PluginGuestError ||
		outcomes["bonny_trap"] != series.PluginTrap {
		t.Fatalf("plug-in spans = %v", outcomes)
	}
}
