// Package seriestest reads the series families in tests.
package seriestest

import (
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
)

// Value returns the counter or gauge value, or the histogram sample count,
// of the series with exactly these labels; 0 when it is absent.
func Value(name string, labels map[string]string) float64 {
	registry := prometheus.NewRegistry()
	series.Register(registry)
	families, err := registry.Gather()
	if err != nil {
		panic(err)
	}
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, metric := range family.GetMetric() {
			if matches(metric, labels) {
				return value(metric)
			}
		}
	}
	return 0
}

func matches(metric *dto.Metric, labels map[string]string) bool {
	if len(metric.GetLabel()) != len(labels) {
		return false
	}
	for _, pair := range metric.GetLabel() {
		if want, ok := labels[pair.GetName()]; !ok || want != pair.GetValue() {
			return false
		}
	}
	return true
}

func value(metric *dto.Metric) float64 {
	switch {
	case metric.Counter != nil:
		return metric.GetCounter().GetValue()
	case metric.Gauge != nil:
		return metric.GetGauge().GetValue()
	case metric.Histogram != nil:
		return float64(metric.GetHistogram().GetSampleCount())
	}
	return 0
}
