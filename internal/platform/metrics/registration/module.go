// Package registration binds the process and cluster collectors to the registrar.
package registration

import (
	"errors"

	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
)

// Module contributes the process and cluster collector registrations.
type Module struct {
	process *metrics.Process
	cluster *metrics.Cluster
}

func New(process *metrics.Process, cluster *metrics.Cluster) *Module {
	return &Module{process: process, cluster: cluster}
}

func (*Module) Name() string { return "metrics" }

func (m *Module) Register(r *registry.Registrar) error {
	return errors.Join(
		r.Metrics(registry.ProcessMetrics, "process collectors", m.process.Collector()),
		r.Metrics(registry.ClusterMetrics, "cluster gauges", m.cluster.Collector()),
	)
}
