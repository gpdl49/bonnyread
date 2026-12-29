package metrics

import "github.com/prometheus/client_golang/prometheus"

var (
	metadataCooldowns *prometheus.CounterVec
	metadataRefreshes *prometheus.CounterVec
	metadataFeedPolls *prometheus.CounterVec
)

func registerMetadataMetrics(registry *prometheus.Registry) {
	metadataCooldowns = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_metadata_cooldowns_total",
		Help: "Cooldowns recorded for a metadata source after a 429, a 503 or a Retry-After (MET-083).",
	}, []string{"source"})
	metadataRefreshes = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_metadata_refreshes_total",
		Help: "Metadata refresh runs by root source and outcome (MET-075).",
	}, []string{"source", "outcome"})
	metadataFeedPolls = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_metadata_change_feed_polls_total",
		Help: "Change-feed polls by source and outcome (MET-070, MET-071).",
	}, []string{"source", "outcome"})
	registry.MustRegister(metadataCooldowns, metadataRefreshes, metadataFeedPolls)
}

// ObserveMetadataCooldown counts one recorded cooldown of source.
func ObserveMetadataCooldown(source string) {
	if metadataCooldowns != nil {
		metadataCooldowns.WithLabelValues(source).Inc()
	}
}

// ObserveMetadataRefresh counts one refresh of a root of source.
func ObserveMetadataRefresh(source, outcome string) {
	if metadataRefreshes != nil {
		metadataRefreshes.WithLabelValues(source, outcome).Inc()
	}
}

// ObserveMetadataFeedPoll counts one change-feed poll of source.
func ObserveMetadataFeedPoll(source, outcome string) {
	if metadataFeedPolls != nil {
		metadataFeedPolls.WithLabelValues(source, outcome).Inc()
	}
}
