package tv

import (
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
)

// Candidate is one release offered to automatic grabbing.
type Candidate struct {
	Key       string // stored result ID, "managed:<indexer>:<key>"
	IndexerID string
	Release   acquisition.Release // carries the NZB link with the API key removed
	source    pendinggrab.Source
	firstSeen time.Time
	hold      *ent.PendingGrab // the existing hold for this release, if any
}

func NewCandidate(key, indexerID string, release acquisition.Release, source pendinggrab.Source, firstSeen time.Time) Candidate {
	return Candidate{Key: key, IndexerID: indexerID, Release: release, source: source, firstSeen: firstSeen.UTC()}
}
