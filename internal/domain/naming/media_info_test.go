package naming

import (
	"slices"
	"testing"

	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
)

var testProbe = libraryscan.MediaInfo{
	Width: 3840, Height: 2160, Codec: "hevc", BitDepth: 10, HDR: "DV HDR10", Container: "matroska,webm",
	AudioStreams: []libraryscan.AudioStream{
		{Index: 1, Codec: "ac3", Channels: 6, Language: "deu"},
		{Index: 2, Codec: "truehd", Channels: 8, Language: "eng", Default: true},
		{Index: 3, Codec: "aac", Channels: 2, Language: "und"},
	},
	SubtitleStreams: []libraryscan.SubtitleStream{{Index: 4, Language: "fre", Codec: "subrip"}},
}

func TestNamingMediaInfo(t *testing.T) {
	got := MediaInfoFromProbe(testProbe)
	want := MediaInfo{VideoCodec: "h265", VideoBitDepth: 10, VideoDynamicRange: "HDR", VideoDynamicRangeType: "DV HDR10",
		AudioCodec: "TrueHD", AudioChannels: "7.1", AudioLanguages: []string{"de", "en", ""}, SubtitleLanguages: []string{"fr"}}
	if got.VideoCodec != want.VideoCodec || got.VideoBitDepth != want.VideoBitDepth || got.VideoDynamicRange != want.VideoDynamicRange ||
		got.VideoDynamicRangeType != want.VideoDynamicRangeType || got.AudioCodec != want.AudioCodec || got.AudioChannels != want.AudioChannels ||
		!slices.Equal(got.AudioLanguages, want.AudioLanguages) || !slices.Equal(got.SubtitleLanguages, want.SubtitleLanguages) {
		t.Fatalf("media info = %+v, want %+v", *got, want)
	}
	// The tokens render it.
	rendered, _ := Render("{MediaInfo VideoCodec} {MediaInfo VideoDynamicRangeType} {MediaInfo AudioCodec} {MediaInfo AudioChannels}{MediaInfo AudioLanguages}",
		Context{Slot: SlotFile, Movie: Movie{Title: "Lantern Harbor", Year: 2024, MediaInfo: got}})
	if rendered != "h265 DV HDR10 TrueHD 7.1[DE+EN]" {
		t.Fatalf("rendered = %q", rendered)
	}
	sdr := MediaInfoFromProbe(libraryscan.MediaInfo{Codec: "h264", AudioStreams: []libraryscan.AudioStream{{Codec: "pcm_s16le", Channels: 2}}})
	if sdr.VideoDynamicRange != "" || sdr.AudioCodec != "PCM" || sdr.AudioChannels != "2.0" || sdr.VideoCodec != "h264" {
		t.Fatalf("sdr = %+v", *sdr)
	}
	for channels, want := range map[int]string{0: "", 1: "1.0", 2: "2.0", 3: "2.1", 6: "5.1", 8: "7.1"} {
		if got := audioChannels(channels); got != want {
			t.Fatalf("audioChannels(%d) = %q, want %q", channels, got, want)
		}
	}
}
