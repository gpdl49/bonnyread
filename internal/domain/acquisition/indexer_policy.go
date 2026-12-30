package acquisition

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/seeding"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// SeedPolicy returns the configured torrent policy, if any.
func SeedPolicy(indexer *ent.Indexer) *model.TorrentPolicy {
	if indexer == nil {
		return nil
	}
	return indexer.TorrentPolicy
}

// ClientHint returns the preferred torrent client ID, or an empty string.
func ClientHint(indexer *ent.Indexer) string {
	if indexer != nil && indexer.DownloadClientHint != nil {
		return *indexer.DownloadClientHint
	}
	return ""
}

// EffectiveSeedPolicy combines the tracker's advertised minimums with the
// indexer's configured minimums before the download snapshots its goals.
func EffectiveSeedPolicy(indexer *ent.Indexer, attributes map[string]string, seasonPack bool) *model.SeedPolicy {
	return ApplySeedPolicy(indexer, seeding.PolicyFromAttributes(attributes), seasonPack)
}

// ApplySeedPolicy applies current settings to advertised facts retained in
// an interactive result or an automatic candidate.
func ApplySeedPolicy(indexer *ent.Indexer, advertised *model.SeedPolicy, seasonPack bool) *model.SeedPolicy {
	configured := SeedPolicy(indexer)
	if configured == nil {
		return advertised
	}
	var result model.SeedPolicy
	if advertised != nil {
		result = *advertised
	}
	result.MinRatio = stricterMinimum(result.MinRatio, configured.SeedRatio)
	result.MinSeconds = stricterMinimum(result.MinSeconds, configured.SeedSeconds)
	if seasonPack {
		result.MinSeconds = stricterMinimum(result.MinSeconds, configured.PackSeedSeconds)
	}
	if result.MinRatio == nil && result.MinSeconds == nil && result.Private == nil {
		return nil
	}
	return &result
}

func stricterMinimum[T ~float64 | ~int64](first, second *T) *T {
	if first == nil || (second != nil && *second > *first) {
		return second
	}
	return first
}

// TVCategories preserves the default for existing rows and distinguishes
// an explicit empty scope from an unset override.
func TVCategories(indexer *ent.Indexer) []int {
	if indexer.TvCategories == nil {
		return []int{5000}
	}
	return indexer.TvCategories
}
