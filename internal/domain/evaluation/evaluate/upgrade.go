package evaluate

import "context"

// Revision follows Sonarr Revision.cs: Real is compared first, then
// Version; IsRepack is not part of the ordering (EVL-011).
type Revision struct {
	Version  int  `json:"version"`
	Real     int  `json:"real"`
	IsRepack bool `json:"isRepack,omitempty"`
}

// Compare orders revisions.
func (r Revision) Compare(other Revision) int {
	if c := compareInt(r.Real, other.Real); c != 0 {
		return c
	}
	return compareInt(r.Version, other.Version)
}

// QualityModel is a quality id with its revision.
type QualityModel struct {
	Quality  string   `json:"quality"`
	Revision Revision `json:"revision"`
}

// Propers is the propers and repacks policy (EVL-068).
type Propers string

const (
	PreferAndUpgrade Propers = "PreferAndUpgrade"
	DoNotUpgrade     Propers = "DoNotUpgrade"
	DoNotPrefer      Propers = "DoNotPrefer"
)

// IsRevisionUpgrade requires the same quality, so a WEBRip PROPER never
// upgrades a WEBDL (EVL-065).
func IsRevisionUpgrade(current, candidate QualityModel) bool {
	return current.Quality == candidate.Quality && candidate.Revision.Compare(current.Revision) > 0
}

// QualityCutoffNotMet uses the cutoff, or the first allowed quality when
// upgrades are disabled, and is true for a same-quality revision upgrade
// (EVL-065). candidate may be nil.
func (c *Compiled) QualityCutoffNotMet(current QualityModel, candidate *QualityModel) bool {
	cutoff := c.cutoff
	if !c.UpgradesAllowed {
		cutoff = c.firstAllowed
	}
	if c.QualityIndex(current.Quality) < cutoff {
		return true
	}
	return candidate != nil && IsRevisionUpgrade(current, *candidate)
}

// FormatCutoffNotMet uses upgrade_until_score, or min_cf_score when
// upgrades are disabled (EVL-065).
func (c *Compiled) FormatCutoffNotMet(score int) bool {
	cutoff := c.UpgradeUntilScore
	if !c.UpgradesAllowed {
		cutoff = c.MinFormatScore
	}
	return score < cutoff
}

// CutoffNotMet is the quality cutoff OR the CF cutoff (EVL-065).
func (c *Compiled) CutoffNotMet(current QualityModel, score int, candidate *QualityModel) bool {
	return c.QualityCutoffNotMet(current, candidate) || c.FormatCutoffNotMet(score)
}

// Upgrade applies Sonarr UpgradableSpecification.IsUpgradable in the order
// of EVL-064. It returns "" when the candidate upgrades the current holder,
// otherwise the rejection code.
func (c *Compiled) Upgrade(current QualityModel, currentScore int, candidate QualityModel, candidateScore int, propers Propers) Code {
	qualityCompare := c.compareQuality(candidate.Quality, current.Quality)
	if qualityCompare > 0 && c.QualityCutoffNotMet(current, nil) {
		return ""
	}
	if qualityCompare < 0 {
		return BetterQuality
	}
	revisionCompare := candidate.Revision.Compare(current.Revision)
	if propers != DoNotPrefer && revisionCompare > 0 {
		return ""
	}
	if !c.UpgradesAllowed {
		return UpgradesNotAllowed
	}
	if propers != DoNotPrefer && revisionCompare < 0 {
		return BetterRevision
	}
	if qualityCompare > 0 {
		return QualityCutoff
	}
	if candidateScore <= currentScore {
		return CustomFormatScore
	}
	if currentScore >= c.UpgradeUntilScore {
		return CustomFormatCutoff
	}
	if candidateScore < currentScore+c.UpgradeScoreIncrement {
		return MinCustomFormatScore
	}
	return ""
}

// Wanted reports whether automatic search should look for the slot: it has
// no file, or a file has not met the cutoff (EVL-065). In-flight holders are
// left to the grab-time evaluation.
func (c *Compiled) Wanted(ctx context.Context, target Target) bool {
	files := 0
	for _, holder := range target.Incumbents {
		if holder.Kind != File {
			continue
		}
		files++
		facts := holder.Facts
		score, _ := c.score(ctx, &facts)
		if c.CutoffNotMet(holder.Quality, score, nil) {
			return true
		}
	}
	return files == 0
}

// HolderCutoff reports which cutoff a file holder has not met: the quality
// cutoff, and the custom-format score cutoff (EVL-065), with the holder's
// custom-format score. The backlog search queue keeps the two apart
// (05-downloads.md DLD-113 cutoff_unmet and cf_below_cutoff), per file.
func (c *Compiled) HolderCutoff(ctx context.Context, holder Incumbent) (quality, format bool, score int) {
	facts := holder.Facts
	score, _ = c.score(ctx, &facts)
	return c.QualityCutoffNotMet(holder.Quality, nil), c.FormatCutoffNotMet(score), score
}
