package metrics

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
)

// regexSource labels timeouts from the shared .NET regex path (PLT-134).
const regexSource = "dotnetregex"

func registerRegexMetrics(registry *prometheus.Registry) {
	timeouts := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_regex_timeouts_total",
		Help: "Regex match timeouts by source (PLT-134).",
	}, []string{"source"})
	slow := prometheus.NewCounter(prometheus.CounterOpts{
		Name: "bonnyread_regex_slow_patterns_total",
		Help: "Compiled patterns that timed out for the first time (EVL-048).",
	})
	evictions := prometheus.NewCounter(prometheus.CounterOpts{
		Name: "bonnyread_regex_cache_evictions_total",
		Help: "LRU evictions from the dotnetregex compile caches.",
	})
	entries := prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "bonnyread_regex_cache_entries",
		Help: "Patterns held in the shared dotnetregex compile cache.",
	}, func() float64 { return float64(dotnetregex.SharedLen()) })
	registry.MustRegister(timeouts, slow, evictions, entries)
	// Pre-create the series so it is exported at zero.
	timeoutCounter := timeouts.WithLabelValues(regexSource)
	dotnetregex.SetHooks(&dotnetregex.Hooks{
		MatchTimeout:             timeoutCounter.Inc,
		CustomFormatMatchTimeout: timeouts.WithLabelValues("custom_format").Inc,
		CardigannMatchTimeout:    timeouts.WithLabelValues("cardigann").Inc,
		PatternSlow:              slow.Inc,
		CacheEvict:               evictions.Inc,
	})
}
