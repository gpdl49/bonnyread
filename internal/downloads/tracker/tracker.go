// Package tracker is the shared tracker-message classifier of DLD-005: it
// turns the free text a torrent client or tracker reports for an announce
// into a typed status at the adapter boundary, so that nothing downstream
// branches on client text (DLD-004).
package tracker

import "strings"

// Status is the classified tracker state of one torrent (DLD-021).
type Status string

const (
	Unknown      Status = "unknown"
	OK           Status = "ok"
	Unregistered Status = "unregistered"
	Down         Status = "down"
)

// unregistered are announce failure texts that mean the tracker no longer
// knows the torrent: deleted, trumped, never uploaded or the wrong hash.
// They are matched case-insensitively as substrings.
var unregistered = []string{
	"unregistered",
	"not registered",
	"torrent not found",
	"torrent does not exist",
	"torrent doesn't exist",
	"unknown torrent",
	"unknown info_hash",
	"unknown infohash",
	"info_hash not found",
	"infohash not found",
	"info hash not found",
	"torrent has been deleted",
	"torrent was deleted",
	"has been deleted",
	"torrent is not authorized",
	"trumped",
	"nuked",
	"retitled",
	"dupe",
	"complete season uploaded",
	"specifically banned",
	"torrent has been nuked",
	"not exist",
}

// transient are texts that report a tracker or network problem rather than
// a verdict about the torrent. They win over unregistered so that "torrent
// not found, try again later" style maintenance replies never fail a grab.
var transient = []string{
	"maintenance",
	"try again",
	"temporarily",
	"timed out",
	"timeout",
	"unreachable",
	"could not connect",
	"couldn't connect",
	"connection refused",
	"connection reset",
	"host not found",
	"tracker is down",
	"too many requests",
	"rate limit",
	"bad gateway",
	"service unavailable",
	"gateway timeout",
	"internal server error",
}

// Classify classifies one failed announce message. An empty message is
// Unknown; any other text that is neither unregistered nor transient is
// Down, because the announce did fail.
func Classify(message string) Status {
	text := strings.ToLower(strings.TrimSpace(message))
	if text == "" {
		return Unknown
	}
	for _, pattern := range transient {
		if strings.Contains(text, pattern) {
			return Down
		}
	}
	for _, pattern := range unregistered {
		if strings.Contains(text, pattern) {
			return Unregistered
		}
	}
	return Down
}

// Announce is one tracker's latest announce outcome.
type Announce struct {
	// Contacted is false while the client has not announced yet, or the
	// tracker is disabled; such a tracker says nothing.
	Contacted bool
	// Working is true when the last announce succeeded.
	Working bool
	// Message is the client's or tracker's text for a failed announce.
	Message string
}

// Summarise folds a torrent's trackers into one status. Any working tracker
// makes the torrent OK, because the swarm is still reachable through it.
// Otherwise one unregistered verdict wins over down; trackers that were not
// contacted leave the torrent Unknown.
func Summarise(announces []Announce) Status {
	status := Unknown
	for _, announce := range announces {
		if !announce.Contacted {
			continue
		}
		if announce.Working {
			return OK
		}
		switch Classify(announce.Message) {
		case Unregistered:
			status = Unregistered
		case Down, Unknown:
			if status == Unknown {
				status = Down
			}
		}
	}
	return status
}
