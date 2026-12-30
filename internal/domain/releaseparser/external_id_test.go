package releaseparser

import "testing"

func TestNormalizeExternalID(t *testing.T) {
	for _, input := range []string{"0133093", "133093", "tt0133093"} {
		if got := NormalizeExternalID("imdb", input); got != "tt0133093" {
			t.Errorf("IMDb input %q normalized to %q", input, got)
		}
	}
	for _, provider := range []string{"imdb", "tmdb", "tvdb"} {
		for _, value := range []string{"", "0", "000", "none"} {
			if got := NormalizeExternalID(provider, value); got != "" {
				t.Errorf("%s unknown value %q normalized to %q", provider, value, got)
			}
		}
	}
}
