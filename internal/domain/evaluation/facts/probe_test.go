package facts

import (
	"slices"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
)

// All titles are invented for Bonnyread.

func TestApplyProbe(t *testing.T) {
	named, err := Movie(arr.Engine{}, "Lantern.Harbor.2024.2160p.WEB-DL.DDP5.1.HDR.x265-GRP", cond.Facts{}, Item{})
	if err != nil {
		t.Fatal(err)
	}
	// The name says HDR10 and h265 and nothing about audio or container.
	if named.Audio.Known || named.Container.Known || named.BitDepth.Known || !slices.Equal(named.HDR.Value, []string{"hdr10"}) {
		t.Fatalf("named = %+v", named)
	}
	probed := ApplyProbe(named, Probe{Video: true, VideoCodec: "hevc", BitDepth: 10, HDR: "DV HDR10", Container: "matroska,webm",
		Audio: []ProbeAudio{{Codec: "truehd", Channels: 8}, {Codec: "ac3", Channels: 6}, {Codec: "truehd", Channels: 2}, {Codec: "pcm_s24le"}}})
	if probed.Codec.Value != "h265" || probed.BitDepth.Value != "10" || probed.Container.Value != "mkv" ||
		!slices.Equal(probed.HDR.Value, []string{"dolby_vision", "hdr10"}) || !slices.Equal(probed.Audio.Value, []string{"truehd", "ac3", "pcm"}) {
		t.Fatalf("probed = %+v", probed)
	}
	// A probe that found an SDR stream overrides an HDR name; an unmapped
	// codec keeps the name's value; no video stream keeps every video fact.
	sdr := ApplyProbe(named, Probe{Video: true, VideoCodec: "mpeg4"})
	if sdr.HDR.Value == nil || len(sdr.HDR.Value) != 0 || !sdr.HDR.Known || sdr.Codec.Value != "h265" || sdr.BitDepth.Known {
		t.Fatalf("sdr = %+v", sdr)
	}
	audioOnly := ApplyProbe(named, Probe{Audio: []ProbeAudio{{Codec: "unknown"}}, Container: "something"})
	if !slices.Equal(audioOnly.HDR.Value, []string{"hdr10"}) || audioOnly.Audio.Known || audioOnly.Container.Known {
		t.Fatalf("audio only = %+v", audioOnly)
	}

	// A condition on a probed fact now decides instead of staying unknown.
	set, err := cond.Compile([]cond.Condition{{Name: "atmos-capable", Type: cond.Audio, Values: []string{"truehd"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := set.Evaluate(t.Context(), cond.NewInput(&named), false).Outcome; got != cond.Unknown {
		t.Fatalf("named outcome = %v", got)
	}
	if got := set.Evaluate(t.Context(), cond.NewInput(&probed), false).Outcome; got != cond.Pass {
		t.Fatalf("probed outcome = %v", got)
	}
}
