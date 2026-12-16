package metrics

import (
	"slices"

	"github.com/prometheus/client_golang/prometheus"
)

var unmatchedCodes = []string{"NotWantedKind", "Unparseable", "Obfuscated", "Sample", "SearchMismatch", "UnknownTitle"}

func registerEvaluationMetrics(registry *prometheus.Registry) *prometheus.CounterVec {
	rejections := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_evaluation_rejections_total",
		Help: "Unmatched candidate evaluations by reason code (EVL-099).",
	}, []string{"code"})
	registry.MustRegister(rejections)
	for _, code := range unmatchedCodes {
		rejections.WithLabelValues(code)
	}
	return rejections
}

// ObserveUnmatchedRelease counts an evaluation without retaining its identity.
func (p *Process) ObserveUnmatchedRelease(code string) {
	if !slices.Contains(unmatchedCodes, code) {
		code = "UnknownTitle"
	}
	p.evaluationRejections.WithLabelValues(code).Inc()
}
