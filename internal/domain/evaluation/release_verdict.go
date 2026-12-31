package evaluation

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/seeding"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// ReleaseVerdict evaluates one release into the stored record (RSS verdicts carry
// no NZB link).
func ReleaseVerdict(ctx context.Context, id, indexerID string, release acquisition.Release,
	engine releaseparser.Engine, profile *ent.QualityProfile, compiled *evaluate.Compiled, target evaluate.Target,
	options evaluate.Options, libraryGen, profileGen int64, torrentConfigured bool, torrentTarget func(context.Context, evaluate.Target, string) evaluate.Target) model.Release {
	result := NewRelease(id, release, libraryGen, profileGen)
	if compiled == nil {
		result.Reasons = []string{ProfileMissing}
		result.Matched = evaluate.MatchesMovie(engine, release.Title, target)
	} else {
		target := torrentTarget(ctx, target, string(result.Protocol))
		input := EvaluateRelease(id, indexerID, release)
		d := compiled.Evaluate(ctx, input, target, options)
		if options.Mode == evaluate.Interactive {
			d = compiled.Timing(d, input, target, target.Delay, options.Now, options)
		}
		result.Metadata = ReleaseMetadata(release, d)
		ApplyVerdict(&result, profile, d)
	}
	ObserveUnmatched(result)
	if result.Protocol == model.ProtocolTorrent {
		result.Seed = seeding.PolicyFromAttributes(release.Attributes)
		if !torrentConfigured {
			acquisition.RejectTorrent(&result)
		}
	}
	return result
}

// SearchVerdict adds the trusted NZB link to a verdict.
func SearchVerdict(result model.Release, release acquisition.Release, torrentConfigured bool) model.Release {
	if result.Protocol == model.ProtocolUsenet || torrentConfigured {
		result.NZBURL = release.Download
		if release.Download == "" {
			result.Accepted = false
			result.Reasons = append(result.Reasons, "untrusted_nzb_origin")
		}
	}
	return result
}
