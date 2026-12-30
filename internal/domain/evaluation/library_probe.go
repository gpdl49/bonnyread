package evaluation

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/library/probe"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/facts"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// probeFacts converts a VideoProber result for condition facts.
func probeFacts(info libraryscan.MediaInfo) facts.Probe {
	p := facts.Probe{VideoCodec: info.Codec, BitDepth: info.BitDepth, HDR: info.HDR, Container: info.Container,
		Video: info.Codec != "" || info.Width > 0}
	for _, stream := range info.AudioStreams {
		p.Audio = append(p.Audio, facts.ProbeAudio{Codec: stream.Codec, Channels: stream.Channels})
	}
	return p
}

// WithProbe overlays a library file's cached probe on an incumbent's facts,
// so custom-format conditions on codec, HDR, bit depth, audio and container
// read what the file holds rather than only its name (EVL-009, IMP-014).
// Evaluation never probes: a file not probed yet keeps its name facts.
func WithProbe(ctx context.Context, client *ent.Client, file *ent.CatalogFile, incumbent *evaluate.Incumbent) *libraryscan.MediaInfo {
	info := probe.Cached(ctx, client, file)
	ApplyFileProbe(incumbent, info)
	return info
}

// ApplyFileProbe adds cached media facts to a file holder.
func ApplyFileProbe(incumbent *evaluate.Incumbent, info *libraryscan.MediaInfo) {
	if info != nil {
		incumbent.Facts = facts.ApplyProbe(incumbent.Facts, probeFacts(*info))
	}
}
