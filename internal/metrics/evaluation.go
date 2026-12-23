package metrics

import (
	"slices"

	"github.com/prometheus/client_golang/prometheus"
)

var unmatchedCodes = []string{"NotWantedKind", "Unparseable", "Obfuscated", "Sample", "SearchMismatch", "UnknownTitle"}

func registerEvaluationMetrics(registry *prometheus.Registry) (*prometheus.CounterVec, prometheus.Counter) {
	rejections := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_evaluation_rejections_total",
		Help: "Unmatched candidate evaluations by reason code (EVL-099).",
	}, []string{"code"})
	fallback := prometheus.NewCounter(prometheus.CounterOpts{
		Name: "bonnyread_evaluation_selection_fallback_total",
		Help: "Selection components that exhausted the exact search budget (EVL-086).",
	})
	registry.MustRegister(rejections, fallback)
	for _, code := range unmatchedCodes {
		rejections.WithLabelValues(code)
	}
	return rejections, fallback
}

// ObserveUnmatchedRelease counts an evaluation without retaining its identity.
func (p *Process) ObserveUnmatchedRelease(code string) {
	if !slices.Contains(unmatchedCodes, code) {
		code = "UnknownTitle"
	}
	p.evaluationRejections.WithLabelValues(code).Inc()
}

// ObserveSelectionFallback counts the components that used greedy selection.
func (p *Process) ObserveSelectionFallback(components int) {
	p.evaluationSelectionFallback.Add(float64(components))
}
