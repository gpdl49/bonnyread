package importpipeline

import (
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// SampleResult is the result of sample detection (IMP-031).
type SampleResult int

const (
	NotSample SampleResult = iota
	IsSample
	SampleUnknown
)

// SampleInput is what sample detection reads. Runtime is the probed
// runtime, nil when the probe could not read it. ExpectedMinutes is the
// items' expected runtime: the sum of the episodes' runtimes (each falling
// back to the series runtime), or the movie's runtime.
type SampleInput struct {
	Path            string
	Special         bool
	Runtime         *time.Duration
	ExpectedMinutes int
}

// DetectSample ports Sonarr's DetectSample.IsSample(LocalEpisode) (IMP-031):
// specials, .flv and .strm files are never samples; an unreadable runtime is
// indeterminate; a zero runtime or one under the tier minimum is a sample.
// An expected runtime of zero defaults to 45 minutes.
func DetectSample(in SampleInput) SampleResult {
	if in.Special {
		return NotSample
	}
	switch strings.ToLower(filepath.Ext(in.Path)) {
	case ".flv", ".strm":
		return NotSample
	}
	if in.Runtime == nil {
		return SampleUnknown
	}
	expected := in.ExpectedMinutes
	if expected == 0 {
		expected = 45
	}
	runtime := *in.Runtime
	if runtime.Minutes() == 0 || runtime.Seconds() < float64(minimumRuntimeSeconds(expected)) {
		return IsSample
	}
	return NotSample
}

// minimumRuntimeSeconds is Sonarr's GetMinimumAllowedRuntime tier table.
func minimumRuntimeSeconds(expectedMinutes int) int {
	switch {
	case expectedMinutes <= 3: // anime shorts
		return 15
	case expectedMinutes <= 10: // webisodes
		return 90
	case expectedMinutes <= 30: // 30-minute episodes
		return 300
	default: // 60-minute episodes and movies
		return 600
	}
}

// SampleRejection returns the file rejection of a detection result, or
// false for NotSample (IMP-031): Sample is benign, an unreadable runtime
// is SampleIndeterminate.
func SampleRejection(result SampleResult, in SampleInput) (Rejection, bool) {
	params := map[string]string{"expectedMinutes": strconv.Itoa(in.ExpectedMinutes)}
	if in.Runtime != nil {
		params["runtimeSeconds"] = strconv.Itoa(int(in.Runtime.Seconds()))
	}
	switch result {
	case IsSample:
		return Reject(Sample, params), true
	case SampleUnknown:
		return Reject(SampleIndeterminate, params), true
	default:
		return Rejection{}, false
	}
}

// FileQuality is what the upgrade comparator reads of a file: its rank in
// the slot's profile (higher is better; from the evaluation engine's
// quality order), its revision and its custom-format score.
type FileQuality struct {
	Quality         string
	QualityRank     int
	RevisionVersion int
	RevisionReal    int
	Score           int
}

func compare(a, b int) int {
	switch {
	case a > b:
		return 1
	case a < b:
		return -1
	}
	return 0
}

// UpgradeRejection decides whether candidate may replace existing in its
// slot (IMP-032): it must be better by quality, then revision (real, then
// version, as Sonarr's Revision), then custom-format score. A candidate
// that ties on all three is not better and gets NotCustomFormatUpgrade.
// Sonarr accepts a full tie at import; the spec requires "better".
func UpgradeRejection(existing, candidate FileQuality) (Rejection, bool) {
	params := map[string]string{"existing": existing.Quality, "new": candidate.Quality}
	switch compare(candidate.QualityRank, existing.QualityRank) {
	case 1:
		return Rejection{}, false
	case -1:
		return Reject(NotQualityUpgrade, params), true
	}
	revision := compare(candidate.RevisionReal, existing.RevisionReal)
	if revision == 0 {
		revision = compare(candidate.RevisionVersion, existing.RevisionVersion)
	}
	switch revision {
	case 1:
		return Rejection{}, false
	case -1:
		return Reject(NotRevisionUpgrade, params), true
	}
	if candidate.Score > existing.Score {
		return Rejection{}, false
	}
	params["existingScore"], params["newScore"] = strconv.Itoa(existing.Score), strconv.Itoa(candidate.Score)
	return Reject(NotCustomFormatUpgrade, params), true
}
