package facts

import (
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
)

func TestTVFactsUseSonarrQualityAndGroup(t *testing.T) {
	f, err := TV(arr.Engine{}, "Harbor.Beacon.S01.2160p.COMPLETE.UHD.BluRay.HEVC-QUAY", cond.Facts{}, Item{})
	if err != nil {
		t.Fatal(err)
	}
	if f.Resolution.Value != "2160p" || f.QualityModifier.Value != "none" || f.ReleaseGroup.Value != "QUAY" {
		t.Fatalf("quality = %q, modifier = %q, group = %q", f.Quality.Value, f.QualityModifier.Value, f.ReleaseGroup.Value)
	}
}
