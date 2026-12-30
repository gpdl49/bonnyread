package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
)

// TV jobs use workArgs with a TVDownload ID as the target and no movie ID.
// Submit and observe run attempt.downloadTV. Import runs attempt.importTV,
// which places a journaled payload and records the library file.
const (
	tvSubmitAction  = workflow.TVSubmitAction
	tvObserveAction = workflow.TVObserveAction
	tvImportAction  = workflow.TVImportAction
)

// tvFileTimeout bounds a TV job that can hash or copy an episode, like library
// scans and backups. Import does both. Observe hashes a finished payload, and
// so does submit when the client already holds the download's marker.
const tvFileTimeout = workflow.TVFileTimeout

// tvDownloadSubject is the fence that every job for one TV download claims.
func tvDownloadSubject(id string) string { return workflow.TVDownloadSubject(id) }

type tvDownloader = tv.UsenetClient

const tvFetchTimeout = tv.FetchTimeout
const tvPlanRetryDelay = tv.PlanRetryDelay
