package series

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Area process metrics: acquisition (ACQ-117, ACQ-161), evaluation
// (EVL-044, EVL-105), downloads (DLD-123) and import (IMP-091). Database
// gauges of these areas are on /metrics/cluster (internal/platform/metrics).

var (
	acquisitionRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_acquisition_requests_total",
		Help: "Outbound indexer requests by indexer, facet, failure class (none on success) and outcome (ACQ-117).",
	}, []string{"indexer", "facet", "class", "outcome"})
	acquisitionSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "bonnyread_acquisition_request_seconds",
		Help:    "Outbound indexer request time by indexer and facet, excluding the rate-limit wait (ACQ-117).",
		Buckets: []float64{.05, .1, .25, .5, 1, 2.5, 5, 10, 30},
	}, []string{"indexer", "facet"})

	evaluationBuckets = []float64{.00005, .0001, .00025, .0005, .001, .0025, .005, .01, .025, .1}
	evaluationParse   = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name: "bonnyread_evaluation_parse_seconds", Help: "Release title parse time per evaluation (EVL-105).", Buckets: evaluationBuckets,
	})
	evaluationMatch = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name: "bonnyread_evaluation_match_seconds", Help: "Parse and match stage time per evaluation (EVL-105).", Buckets: evaluationBuckets,
	})
	evaluationCF = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name: "bonnyread_evaluation_cf_seconds", Help: "Custom format scoring time per evaluation (EVL-105).", Buckets: evaluationBuckets,
	})
	evaluationTotal = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name: "bonnyread_evaluation_total_seconds", Help: "Whole evaluation time, excluding enrichment and the grab transaction (EVL-105).", Buckets: evaluationBuckets,
	})
	evaluationEnrich = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name: "bonnyread_evaluation_enrich_seconds", Help: "Lazy enrichment time, reported apart from evaluation (EVL-044).",
		Buckets: []float64{.01, .05, .1, .25, .5, 1, 2.5, 5, 10, 30},
	})
	evaluationDeadline = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "bonnyread_evaluation_deadline_exceeded_total", Help: "Enrichment calls that reached their deadline (EVL-044).",
	})
	evaluationGrabConflicts = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "bonnyread_evaluation_grab_conflicts_total", Help: "Grab transactions that lost to a concurrent grab for the same slot (EVL-105).",
	})

	networkChecks = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_network_checks_total", Help: "Node-local outbound network observations by route class, state and reason.",
	}, []string{"route", "state", "reason"})

	downloadPolicyFirings = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_download_policy_firings_total", Help: "Download policy firings by condition and action (DLD-123).",
	}, []string{"condition", "action"})
	downloadPhaseSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "bonnyread_download_phase_seconds", Help: "Time a download spent in a phase when it left it (DLD-123).",
		Buckets: []float64{1, 10, 60, 300, 900, 3600, 4 * 3600, 12 * 3600, 86400, 7 * 86400},
	}, []string{"phase"})
	downloadExtractionBytes = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "bonnyread_download_extraction_bytes_total", Help: "Bytes written by archive extraction (DLD-123).",
	})
	downloadExtractionSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "bonnyread_download_extraction_seconds", Help: "Archive extraction time by outcome (DLD-123).",
		Buckets: []float64{1, 5, 15, 60, 300, 900, 3600},
	}, []string{"outcome"})
	downloadHoldSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "bonnyread_download_processing_hold_seconds", Help: "Processing-hold duration by outcome (DLD-123).",
		Buckets: []float64{1, 10, 60, 300, 900, 3600, 4 * 3600, 86400},
	}, []string{"outcome"})
	downloadPollSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "bonnyread_download_client_poll_seconds", Help: "Download client poll latency by client (DLD-123).",
		Buckets: []float64{.01, .05, .1, .25, .5, 1, 2.5, 5, 10},
	}, []string{"client"})
	downloadPollErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_download_client_poll_errors_total", Help: "Failed download client polls by client (DLD-123).",
	}, []string{"client"})
	downloadSeedRatio = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name: "bonnyread_download_seed_ratio", Help: "Share ratio of torrents when their seeding obligation was met (DLD-123).",
		Buckets: []float64{.25, .5, 1, 1.5, 2, 3, 5, 10},
	})
	downloadOrphanBytes = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "bonnyread_download_orphan_bytes_quarantined_total", Help: "Bytes of orphaned download data moved to quarantine (DLD-123).",
	})
	downloadOrphanSkips = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_download_orphan_skips_total",
		Help: "Skipped orphan cleanup runs by reason.",
	}, []string{"reason"})
	downloadOrphanUnidentifiedEntries = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "bonnyread_download_orphan_unidentified_entries",
		Help: "Unidentified data entries that Bonnyread will not touch in each download category root.",
	}, []string{"root"})
	downloadOrphanUnidentifiedBytes = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "bonnyread_download_orphan_unidentified_bytes",
		Help: "Bytes of unidentified data that Bonnyread will not touch in each download category root.",
	}, []string{"root"})
	backlogSearches = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_backlog_searches_total", Help: "Searches the backlog scheduler started, by lane (DLD-123).",
	}, []string{"lane"})
	backlogGrabsPerSearch = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name: "bonnyread_backlog_grabs_per_search", Help: "Grabs that one scheduled search produced (DLD-123).",
		Buckets: []float64{0, 1, 2, 3, 5, 10},
	})
	backlogUpgradesPerCycle = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name: "bonnyread_backlog_upgrades_per_cycle", Help: "Upgrade grabs started by one backlog cycle (DLD-123).",
		Buckets: []float64{0, 1, 2, 5, 10, 25, 50, 100},
	})

	importTransfers = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_import_transfers_total", Help: "Files placed in the library by transfer method (IMP-091).",
	}, []string{"method"})
	importCopyFallbacks = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "bonnyread_import_copy_fallback_total", Help: "Imports that copied because a hardlink or rename was impossible (IMP-091).",
	})
	importOutcomes = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_import_outcomes_total", Help: "Imports that ended, by media kind and status: imported, not_an_upgrade or failed (IMP-095).",
	}, []string{"kind", "status"})
	importRejections = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_import_rejections_total", Help: "Import refusals the reason policy acted on, by rejection code and next step (IMP-095).",
	}, []string{"code", "next"})
	importRetired = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_import_retired_files_total", Help: "Library files an upgrade replaced, by where Clean put them: recycle_bin or deleted (IMP-044).",
	}, []string{"destination"})
)

func areaCollectors() []prometheus.Collector {
	return []prometheus.Collector{
		acquisitionRequests, acquisitionSeconds,
		evaluationParse, evaluationMatch, evaluationCF, evaluationTotal, evaluationEnrich, evaluationDeadline, evaluationGrabConflicts,
		networkChecks, downloadPolicyFirings, downloadPhaseSeconds, downloadExtractionBytes, downloadExtractionSeconds, downloadHoldSeconds,
		downloadPollSeconds, downloadPollErrors, downloadSeedRatio, downloadOrphanBytes,
		downloadOrphanSkips, downloadOrphanUnidentifiedEntries, downloadOrphanUnidentifiedBytes,
		backlogSearches, backlogGrabsPerSearch, backlogUpgradesPerCycle,
		importTransfers, importCopyFallbacks, importOutcomes, importRejections, importRetired,
	}
}

// AcquisitionRequest records one outbound indexer request. class is the
// ACQ-111 failure class, empty on success.
func AcquisitionRequest(indexer, facet, class string, elapsed time.Duration) {
	outcome := "ok"
	if class != "" {
		outcome = "failed"
	} else {
		class = "none"
	}
	acquisitionRequests.WithLabelValues(indexer, facet, class, outcome).Inc()
	acquisitionSeconds.WithLabelValues(indexer, facet).Observe(elapsed.Seconds())
}

// Evaluation stages.
const (
	StageParse = "parse"
	StageMatch = "match"
	StageCF    = "cf"
	StageTotal = "total"
)

// EvaluationStage records the time of one evaluation stage.
func EvaluationStage(stage string, elapsed time.Duration) {
	switch stage {
	case StageParse:
		evaluationParse.Observe(elapsed.Seconds())
	case StageMatch:
		evaluationMatch.Observe(elapsed.Seconds())
	case StageCF:
		evaluationCF.Observe(elapsed.Seconds())
	case StageTotal:
		evaluationTotal.Observe(elapsed.Seconds())
	}
}

// EvaluationEnrichment records one enrichment call.
func EvaluationEnrichment(elapsed time.Duration, deadlineExceeded bool) {
	evaluationEnrich.Observe(elapsed.Seconds())
	if deadlineExceeded {
		evaluationDeadline.Inc()
	}
}

// EvaluationGrabConflict counts a grab that lost to a concurrent grab.
func EvaluationGrabConflict() { evaluationGrabConflicts.Inc() }

// DownloadPolicyFired counts one policy firing.
func DownloadPolicyFired(condition, action string) {
	downloadPolicyFirings.WithLabelValues(condition, action).Inc()
}

// DownloadLeftPhase records the time a download spent in phase.
func DownloadLeftPhase(phase string, elapsed time.Duration) {
	downloadPhaseSeconds.WithLabelValues(phase).Observe(elapsed.Seconds())
}

// DownloadExtracted records one extraction run.
func DownloadExtracted(bytes int64, elapsed time.Duration, failed bool) {
	outcome := "ok"
	if failed {
		outcome = "failed"
	}
	if bytes > 0 {
		downloadExtractionBytes.Add(float64(bytes))
	}
	downloadExtractionSeconds.WithLabelValues(outcome).Observe(elapsed.Seconds())
}

// DownloadHoldEnded records a processing hold's duration and outcome.
func DownloadHoldEnded(outcome string, elapsed time.Duration) {
	downloadHoldSeconds.WithLabelValues(outcome).Observe(elapsed.Seconds())
}

// DownloadClientPolled records one poll of a download client. client is
// the client kind or configured client ID, never a download.
func DownloadClientPolled(client string, elapsed time.Duration, err error) {
	downloadPollSeconds.WithLabelValues(client).Observe(elapsed.Seconds())
	if err != nil {
		downloadPollErrors.WithLabelValues(client).Inc()
	}
}

// DownloadSeedingMet records the ratio of a torrent whose obligation was met.
func DownloadSeedingMet(ratio float64) { downloadSeedRatio.Observe(ratio) }

// DownloadOrphanQuarantined counts quarantined orphan bytes.
func DownloadOrphanQuarantined(bytes int64) {
	if bytes > 0 {
		downloadOrphanBytes.Add(float64(bytes))
	}
}

// DownloadOrphanSkip counts skips using fixed reason labels.
func DownloadOrphanSkip(reason string) {
	if reason != "" {
		downloadOrphanSkips.WithLabelValues(reason).Inc()
	}
}

// DownloadOrphanUnidentified reports informational sizes and counts per root.
func DownloadOrphanUnidentified(root string, entries int, bytes int64) {
	downloadOrphanUnidentifiedEntries.WithLabelValues(root).Set(float64(entries))
	downloadOrphanUnidentifiedBytes.WithLabelValues(root).Set(float64(bytes))
}

// BacklogSearch counts one search the scheduler started in lane.
func BacklogSearch(lane string) { backlogSearches.WithLabelValues(lane).Inc() }

// BacklogSearchGrabs records the grabs one scheduled search produced.
func BacklogSearchGrabs(grabs int) { backlogGrabsPerSearch.Observe(float64(grabs)) }

// BacklogCycleUpgrades records the upgrade grabs of one backlog cycle.
func BacklogCycleUpgrades(upgrades int) { backlogUpgradesPerCycle.Observe(float64(upgrades)) }

// ImportTransfer records one placed file. fallback marks a copy made because
// links were impossible (IMP-091).
func ImportTransfer(method string, fallback bool) {
	importTransfers.WithLabelValues(method).Inc()
	if fallback {
		importCopyFallbacks.Inc()
	}
}

// ImportOutcome records an import that ended (IMP-095). kind is movie or tv.
func ImportOutcome(kind, status string) { importOutcomes.WithLabelValues(kind, status).Inc() }

// ImportRejection records an import refusal the reason policy acted on.
func ImportRejection(code, next string) { importRejections.WithLabelValues(code, next).Inc() }

// ImportRetired records a replaced file that Clean moved to the recycle bin
// or deleted.
func ImportRetired(destination string) { importRetired.WithLabelValues(destination).Inc() }

// NetworkChecked records an observation without exposing its destinations.
func NetworkChecked(proxied bool, state, reason string) {
	route := "direct"
	if proxied {
		route = "proxy"
	}
	networkChecks.WithLabelValues(route, state, reason).Inc()
}
