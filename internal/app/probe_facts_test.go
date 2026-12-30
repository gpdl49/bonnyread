package app

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/library/probe"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
)

// All titles are invented for Bonnyread.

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
	got := naming.MediaInfoFromProbe(testProbe)
	want := naming.MediaInfo{VideoCodec: "h265", VideoBitDepth: 10, VideoDynamicRange: "HDR", VideoDynamicRangeType: "DV HDR10",
		AudioCodec: "TrueHD", AudioChannels: "7.1", AudioLanguages: []string{"de", "en", ""}, SubtitleLanguages: []string{"fr"}}
	if got.VideoCodec != want.VideoCodec || got.VideoBitDepth != want.VideoBitDepth || got.VideoDynamicRange != want.VideoDynamicRange ||
		got.VideoDynamicRangeType != want.VideoDynamicRangeType || got.AudioCodec != want.AudioCodec || got.AudioChannels != want.AudioChannels ||
		!slices.Equal(got.AudioLanguages, want.AudioLanguages) || !slices.Equal(got.SubtitleLanguages, want.SubtitleLanguages) {
		t.Fatalf("media info = %+v, want %+v", *got, want)
	}
	// The tokens render it.
	rendered, _ := naming.Render("{MediaInfo VideoCodec} {MediaInfo VideoDynamicRangeType} {MediaInfo AudioCodec} {MediaInfo AudioChannels}{MediaInfo AudioLanguages}",
		naming.Context{Slot: naming.SlotFile, Movie: naming.Movie{Title: "Lantern Harbor", Year: 2024, MediaInfo: got}})
	if rendered != "h265 DV HDR10 TrueHD 7.1[DE+EN]" {
		t.Fatalf("rendered = %q", rendered)
	}
	sdr := naming.MediaInfoFromProbe(libraryscan.MediaInfo{Codec: "h264", AudioStreams: []libraryscan.AudioStream{{Codec: "pcm_s16le", Channels: 2}}})
	if sdr.VideoDynamicRange != "" || sdr.AudioCodec != "PCM" || sdr.AudioChannels != "2.0" || sdr.VideoCodec != "h264" {
		t.Fatalf("sdr = %+v", *sdr)
	}
	for channels, want := range map[int]string{0: "", 1: "1.0", 2: "2.0", 3: "2.1", 6: "5.1", 8: "7.1"} {
		if got := audioChannels(channels); got != want {
			t.Fatalf("audioChannels(%d) = %q, want %q", channels, got, want)
		}
	}
}

// A file's cached probe reaches its incumbent facts and its naming input;
// a file without a cached result keeps its name facts.
func TestCachedProbeFeedsIncumbentsAndNaming(t *testing.T) {
	h := openIdentityApp(t, nil)
	ctx := t.Context()
	s := h.core.store
	m := newTestMovie(t, s, store.MovieInput{Title: "Lantern Harbor", Year: 2024})
	file := addTestMovieFile(t, s, m.ID, m.RootID, "Lantern Harbor (2024)/Lantern.Harbor.2024.2160p.WEB-DL.HDR.x265-GRP.mkv", 8<<30, catalogfile.SourceImport)
	if info := probe.Cached(ctx, s.Catalog, file); info != nil {
		t.Fatalf("probe without a file key = %+v", info)
	}
	file = s.Catalog.CatalogFile.UpdateOne(file).SetFileKey("2049:77").SetMtimeNs(1234).SaveX(ctx)
	if info := probe.Cached(ctx, s.Catalog, file); info != nil {
		t.Fatalf("probe before caching = %+v", info)
	}
	data, err := json.Marshal(testProbe)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := libraryscan.ContentKey("", libraryscan.Entry{Key: "2049:77", Size: file.SizeBytes, MtimeNs: 1234})
	s.Catalog.ProbeResult.Create().SetContentKey(key).SetSchemaVersion(libraryscan.ProbeSchemaVersion).SetResult(data).
		SetProbedAt(time.Now()).ExecX(ctx)

	target, err := movieEvalTarget(ctx, arr.Engine{}, s.Catalog, testMovie(t, s.Catalog, m.ID), true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var incumbent *evaluate.Incumbent
	for i := range target.Incumbents {
		if target.Incumbents[i].Kind == evaluate.File {
			incumbent = &target.Incumbents[i]
		}
	}
	if incumbent == nil {
		t.Fatalf("no file incumbent: %+v", target.Incumbents)
	}
	f := incumbent.Facts
	if !slices.Equal(f.HDR.Value, []string{"dolby_vision", "hdr10"}) || !slices.Equal(f.Audio.Value, []string{"ac3", "truehd", "aac"}) ||
		f.BitDepth.Value != "10" || f.Container.Value != "mkv" || f.Codec.Value != "h265" {
		t.Fatalf("incumbent facts = %+v", f)
	}
	if info := naming.FileMediaInfo(ctx, s.Catalog, file); info == nil || info.AudioCodec != "TrueHD" {
		t.Fatalf("naming media info = %+v", info)
	}

	// A result from an older prober schema is stale and ignored.
	s.Catalog.ProbeResult.Update().SetSchemaVersion(libraryscan.ProbeSchemaVersion - 1).ExecX(ctx)
	if info := probe.Cached(ctx, s.Catalog, file); info != nil {
		t.Fatalf("stale probe = %+v", info)
	}
}
