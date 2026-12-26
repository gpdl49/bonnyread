package metrics

import "github.com/prometheus/client_golang/prometheus"

// ircMetrics are the IRC ingest series of ACQ-139 and ACQ-161. The network
// label is the network id, which administrators create, so the label set is
// bounded.
type ircMetrics struct {
	up        *prometheus.GaugeVec
	announces *prometheus.CounterVec
}

func registerIRCMetrics(registry *prometheus.Registry) ircMetrics {
	m := ircMetrics{
		up: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "bonnyread_acquisition_irc_network_up",
			Help: "1 while this node holds the IRC network's lease and is connected (ACQ-139).",
		}, []string{"network"}),
		announces: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bonnyread_acquisition_irc_announces_total",
			Help: "IRC announces handed off on this node by outcome: new, seen or failed (ACQ-140).",
		}, []string{"network", "outcome"}),
	}
	registry.MustRegister(m.up, m.announces)
	return m
}

// SetIRCNetworkUp records whether this node is connected to a network.
// Removing the series when this node no longer holds the lease keeps the
// cluster sum at one per connected network.
func (p *Process) SetIRCNetworkUp(network string, up, held bool) {
	if !held {
		p.irc.up.DeleteLabelValues(network)
		return
	}
	value := 0.0
	if up {
		value = 1
	}
	p.irc.up.WithLabelValues(network).Set(value)
}

// ObserveIRCAnnounce counts one announce outcome.
func (p *Process) ObserveIRCAnnounce(network, outcome string) {
	p.irc.announces.WithLabelValues(network, outcome).Inc()
}
