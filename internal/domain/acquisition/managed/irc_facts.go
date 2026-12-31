package managed

import (
	"math"
	"strconv"
	"strings"
	"unicode"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/irc"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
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
	downKnown := downErr == nil && down >= 0 && !math.IsInf(down, 0)
	upKnown := upErr == nil && up >= 0 && !math.IsInf(up, 0)
	scene := strings.ToUpper(r.Origin)
	if downErr != nil && upErr != nil && scene == "" {
		return
	}
	flags := cond.IndexerFlags{DownloadFactor: 1, UploadFactor: 1, DownloadFactorUnknown: !downKnown,
		SceneUnknown: scene != "SCENE" && scene != "O-SCENE" && scene != "P2P" && scene != "INTERNAL"}
	if downKnown {
		flags.DownloadFactor = down
	}
	if upKnown {
		flags.UploadFactor = up
	}
	switch strings.ToUpper(r.Origin) {
	case "INTERNAL":
		flags.Set = append(flags.Set, "internal")
	case "SCENE":
		flags.Set = append(flags.Set, "scene")
	}
	if downErr == nil || upErr == nil {
		r.IndexerFlags = cond.Is(flags)
	}
	r.Scene = cond.Known[bool]{Value: scene == "SCENE" || scene == "O-SCENE", Known: !flags.SceneUnknown}
}

// WithEvaluationIndexer attaches portable indexer facts without retaining credentials.
func WithEvaluationIndexer(release acquisition.Release, row *ent.Indexer) acquisition.Release {
	if row != nil {
		release.IndexerTags = append([]string{}, row.Tags...)
		release.IndexerDefinition = row.DefinitionID
		release.MultiLanguages = strings.FieldsFunc(row.Settings["multi_languages"], func(r rune) bool {
			return unicode.IsSpace(r) || r == ',' || r == ';' || r == '|'
		})
	}
	return release
}
