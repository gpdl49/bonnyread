package acquisition

import (
	"slices"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/fixture"
	"github.com/gpdl49/bonnyread/internal/releaseparser/movie"
)

func TestEvaluateMovieCandidate(t *testing.T) {
	target := Movie{Title: "Lantern Harbor", Year: 2024}
	profile := Profile{AllowedResolutions: []int{1080}, AllowedSources: []string{"webdl"}, PreferredCodec: "h264"}
	tests := []struct {
		name, release string
		accepted      bool
		reasons       []string
	}{
		{"fixture accepted", fixture.AcceptedTitle, true, []string{"movie_matched", "profile_quality_allowed", "preferred_codec_matched"}},
		{"fixture rejected", fixture.RejectedTitle, false, []string{"resolution_not_allowed"}},
		{"wrong year", "Lantern.Harbor.2021.1080p.WEB-DL.x264-BONNY", false, []string{"movie_mismatch"}},
		{"target in group", "Another.Movie.2024.1080p.WEB-DL.x264-Lantern.Harbor", false, []string{"movie_mismatch"}},
		{"target only as subgroup", "[Lantern Harbor] Another.Movie.2024.1080p.WEB-DL.x264", false, []string{"movie_mismatch"}},
		{"year in suffix", "Lantern.Harbor.1080p.WEB-DL.x264-Lantern.Harbor.2024", false, []string{"unparsed_release"}},
		{"sample", "Lantern.Harbor.2024.Sample.1080p.WEB-DL.x264-BONNY.mkv", false, []string{"sample_or_trailer"}},
		{"sample after group", "Lantern.Harbor.2024.1080p.WEB-DL.x264-BONNY-sample.mkv", false, []string{"sample_or_trailer"}},
		{"trailer", "Lantern Harbor (2024) [Trailer] 1080p WEB-DL x264-BONNY", false, []string{"sample_or_trailer"}},
		{"trailer before title", "[Trailer] Lantern Harbor (2024) 1080p WEB-DL x264-BONNY", false, []string{"sample_or_trailer"}},
		{"hash", "b7e2c94f1a0d38e65c7f2a9e4d1b80c3.nzb", false, []string{"obfuscated_release"}},
		{"obfuscated", "Lantern.Harbor.2024.1080p.WEB-DL.x264-BONNY-Obfuscated", false, []string{"obfuscated_release"}},
		{"episode", "Lantern.Harbor.2024.S01E02.1080p.WEB-DL.x264-BONNY", false, []string{"episodic_release"}},
		{"episode after resolution", "Lantern.Harbor.2024.1080p.S01E02E03.WEB-DL.x264-BONNY", false, []string{"episodic_release"}},
		{"x episode", "Lantern.Harbor.2024.1x02.1080p.WEB-DL.x264-BONNY", false, []string{"episodic_release"}},
		{"season pack", "Lantern.Harbor.2024.Season.2.1080p.WEB-DL.x264-BONNY", false, []string{"episodic_release"}},
		{"daily episode", "Lantern.Harbor.2024.03.19.1080p.WEB-DL.x264-BONNY", false, []string{"episodic_release"}},
		{"resolution inferred", "Lantern.Harbor.2024.WEB-DL.x264-BONNY", false, []string{"unknown_resolution"}},
		{"source only in group", "Lantern.Harbor.2024.1080p.x264-WEBDL", false, []string{"source_not_allowed"}},
		{"different source", "Lantern.Harbor.2024.1080p.WEBRip.x264-BONNY", false, []string{"source_not_allowed"}},
		{"oversized title", fixture.AcceptedTitle + strings.Repeat(" ", movie.MaxTitleBytes), false, []string{"unparsed_release"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			accepted, reasons := evaluate(tt.release, target, profile)
			if accepted != tt.accepted || !slices.Equal(reasons, tt.reasons) {
				t.Errorf("evaluate = %v, %v, want %v, %v", accepted, reasons, tt.accepted, tt.reasons)
			}
		})
	}
}
