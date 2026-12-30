package managed

import (
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/irc"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
)

// announceRelease maps announce attributes onto evaluation's announce facts
// and the canonical indexer flags (ACQ-061, 04-evaluation §3.5). IRC
// announces set every attribute; Torznab feeds share the volume factor
// names.
func AnnounceRelease(r *evaluate.Release, attributes map[string]string) {
	r.Uploader = attributes[irc.AttrUploader]
	r.Category = attributes[irc.AttrCategory]
	r.AnnounceType = attributes[irc.AttrAnnounceType]
	r.Origin = attributes[irc.AttrReleaseOrigin]
	if tags := attributes[irc.AttrTrackerTags]; tags != "" {
		for _, tag := range strings.Split(tags, ",") {
			if tag = strings.TrimSpace(tag); tag != "" {
				r.TrackerTags = append(r.TrackerTags, tag)
			}
		}
	}
	down, downErr := strconv.ParseFloat(attributes[irc.AttrDownloadFactor], 64)
	up, upErr := strconv.ParseFloat(attributes[irc.AttrUploadFactor], 64)
	if downErr != nil && upErr != nil {
		return
	}
	flags := cond.IndexerFlags{DownloadFactor: 1, UploadFactor: 1}
	if downErr == nil && down >= 0 {
		flags.DownloadFactor = down
	}
	if upErr == nil && up >= 0 {
		flags.UploadFactor = up
	}
	switch strings.ToUpper(r.Origin) {
	case "INTERNAL":
		flags.Set = append(flags.Set, "internal")
	case "SCENE":
		flags.Set = append(flags.Set, "scene")
	}
	r.IndexerFlags = cond.Is(flags)
}
