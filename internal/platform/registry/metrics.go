package registry

import (
	"fmt"

	"github.com/prometheus/client_golang/prometheus"
)

type MetricScope string

const (
	ProcessMetrics MetricScope = "process"
	ClusterMetrics MetricScope = "cluster"
)

type metricBinding struct {
	entry
	scope     MetricScope
	collector prometheus.Collector
}

func (r *Registrar) Metrics(scope MetricScope, name string, collector prometheus.Collector) error {
	e, err := r.add("metrics ("+string(scope)+")", name)
	if err != nil {
		return err
	}
	if scope != ProcessMetrics && scope != ClusterMetrics {
		return r.fail(fmt.Errorf("%s: unknown scrape scope", e))
	}
	if collector == nil {
		return r.fail(fmt.Errorf("%s: missing collector", e))
	}
	r.metricEntries = append(r.metricEntries, metricBinding{entry: e, scope: scope, collector: collector})
	return nil
}

func (r *Registrar) bindMetrics() error {
	r.metrics = make(map[MetricScope]*prometheus.Registry)
	for _, metric := range r.metricEntries {
		target := r.metrics[metric.scope]
		if target == nil {
			target = prometheus.NewRegistry()
			r.metrics[metric.scope] = target
		}
		if err := target.Register(metric.collector); err != nil {
			return fmt.Errorf("%s: %w", metric.entry, err)
		}
	}
	return nil
}

func (r *Registrar) Gatherer(scope MetricScope) (prometheus.Gatherer, error) {
	if err := r.Ready(); err != nil {
		return nil, err
	}
	target := r.metrics[scope]
	if target == nil {
		return nil, fmt.Errorf("missing metrics for scope %q", scope)
	}
	return target, nil
}
