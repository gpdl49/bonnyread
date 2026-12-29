package libraryscan

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDecodeProbeStreams(t *testing.T) {
	info, err := decodeProbe([]byte(`{"streams":[
		{"codec_type":"subtitle","index":0,"codec_name":"ass","tags":{"language":"eng"},"disposition":{"forced":1}},
		{"codec_type":"audio","index":1,"codec_name":"aac","disposition":{"default":1}},
		{"codec_type":"video","index":2,"codec_name":"h264","width":1920,"height":800},
		{"codec_type":"video","index":3,"codec_name":"mjpeg","width":320,"height":320},
		{"codec_type":"subtitle","index":4,"codec_name":"subrip","disposition":{"default":1}},
		{"codec_type":"subtitle","index":5,"codec_name":"hdmv_pgs_subtitle","tags":{"language":"jpn"},"disposition":{"hearing_impaired":1,"default":0}},
		{"codec_type":"subtitle","index":6,"codec_name":"dvd_subtitle"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := MediaInfo{Width: 1920, Height: 800, Codec: "h264", AudioStreams: []AudioStream{{Index: 1, Codec: "aac", Language: "und", Default: true}}, SubtitleStreams: []SubtitleStream{
		{Index: 0, Codec: "ass", Language: "eng", Forced: true},
		{Index: 4, Codec: "subrip", Language: "und", Default: true},
		{Index: 5, Codec: "hdmv_pgs_subtitle", Language: "jpn", HearingImpaired: true},
		{Index: 6, Codec: "dvd_subtitle", Language: "und"},
	}}
	if !reflect.DeepEqual(info, want) {
		t.Fatalf("probe = %+v, want %+v", info, want)
	}
}

func TestDecodeProbeFormatHDRAudioAndChapters(t *testing.T) {
	info, err := decodeProbe([]byte(`{"format":{"format_name":"matroska,webm","duration":"5400.250000"},
		"chapters":[{"start_time":"0.000000","end_time":"600.000000","tags":{"title":"Opening"}},{"start_time":"600.000000","end_time":"5400.250000"}],
		"streams":[
		{"codec_type":"video","index":0,"codec_name":"hevc","width":3840,"height":1600,"pix_fmt":"yuv420p10le","color_transfer":"smpte2084","color_primaries":"bt2020",
		 "side_data_list":[{"side_data_type":"DOVI configuration record"}]},
		{"codec_type":"audio","index":1,"codec_name":"truehd","channels":8,"tags":{"language":"eng"},"disposition":{"default":1}},
		{"codec_type":"audio","index":2,"codec_name":"ac3","channels":6,"tags":{"language":"fre"}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := MediaInfo{Width: 3840, Height: 1600, Codec: "hevc", BitDepth: 10, HDR: "DV HDR10", Container: "matroska,webm", RuntimeSeconds: 5400.25,
		AudioStreams: []AudioStream{{Index: 1, Codec: "truehd", Channels: 8, Language: "eng", Default: true}, {Index: 2, Codec: "ac3", Channels: 6, Language: "fre"}},
		Chapters:     []Chapter{{StartSeconds: 0, EndSeconds: 600, Title: "Opening"}, {StartSeconds: 600, EndSeconds: 5400.25}}}
	if !reflect.DeepEqual(info, want) {
		t.Fatalf("probe = %+v, want %+v", info, want)
	}
	if info.Resolution() != 2160 {
		t.Fatalf("resolution = %d", info.Resolution())
	}
}

func TestHDRFormatAndBitDepth(t *testing.T) {
	for _, tc := range []struct {
		dv       bool
		transfer string
		want     string
	}{{false, "smpte2084", "HDR10"}, {false, "arib-std-b67", "HLG"}, {true, "", "DV"}, {true, "arib-std-b67", "DV HLG"}, {false, "bt709", ""}} {
		if got := hdrFormat(tc.dv, tc.transfer); got != tc.want {
			t.Errorf("hdrFormat(%v, %q) = %q, want %q", tc.dv, tc.transfer, got, tc.want)
		}
	}
	for _, tc := range []struct {
		bits, format string
		want         int
	}{{"10", "", 10}, {"", "yuv420p10le", 10}, {"", "yuv420p12le", 12}, {"", "yuv420p", 8}, {"", "", 0}} {
		if got := bitDepth(tc.bits, tc.format); got != tc.want {
			t.Errorf("bitDepth(%q, %q) = %d, want %d", tc.bits, tc.format, got, tc.want)
		}
	}
}

func TestContentKey(t *testing.T) {
	key, err := ContentKey("relative", Entry{Key: "1:2", Size: 3, MtimeNs: 4})
	if err != nil || key != "1:2:3:4" {
		t.Fatalf("inode key = %q, %v", key, err)
	}
	path := filepath.Join(t.TempDir(), "movie.mkv")
	data := make([]byte, 3<<20)
	for i := range data {
		data[i] = byte(i)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	entry := Entry{Size: int64(len(data)), MtimeNs: 9}
	first, err := ContentKey(path, entry)
	if err != nil || !strings.HasPrefix(first, "h:3145728:9:") {
		t.Fatalf("hash key = %q, %v", first, err)
	}
	// A change in the middle MiB changes the key; one between the sampled
	// ranges does not.
	data[len(data)/2] ^= 0xff
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if second, _ := ContentKey(path, entry); second == first {
		t.Fatal("middle change kept the key")
	}
	if _, err := ContentKey("relative", Entry{}); err == nil {
		t.Fatal("relative path accepted without an inode key")
	}
}

func TestDecodeProbeLegacyVideo(t *testing.T) {
	info, err := decodeProbe([]byte(`{"streams":[{"width":1280,"height":720,"codec_name":"hevc"}]}`))
	if err != nil || info.Resolution() != 720 || info.Codec != "hevc" || len(info.SubtitleStreams) != 0 {
		t.Fatalf("probe = %+v, err = %v", info, err)
	}
}

func TestDecodeProbeErrors(t *testing.T) {
	for _, data := range []string{
		`{`, `{"streams":[]}`, `{"streams":[{"codec_type":"subtitle","index":0}]}`,
		`{"streams":[{"codec_type":"video"},{"codec_type":"subtitle"}]}`,
		`{"streams":[{"codec_type":"video"},{"codec_type":"subtitle","index":-1}]}`,
	} {
		if _, err := decodeProbe([]byte(data)); err == nil {
			t.Errorf("accepted invalid probe %s", data)
		}
	}
}

func TestFFprobeGeneratedSubtitles(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	prober := FindFFprobe()
	if err != nil || prober == nil {
		t.Skip("requires ffmpeg and ffprobe")
	}
	dir := t.TempDir()
	sub := filepath.Join(dir, "example.srt")
	if err := os.WriteFile(sub, []byte("1\n00:00:00,000 --> 00:00:00,500\nExample\n"), 0600); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(dir, "example.mkv")
	cmd := exec.CommandContext(t.Context(), ffmpeg, "-v", "error", "-f", "lavfi", "-i", "color=size=64x48:rate=1",
		"-i", sub, "-map", "0:v", "-map", "1:s", "-map", "1:s", "-t", "1", "-c:v", "ffv1", "-c:s", "srt",
		"-metadata:s:s:0", "language=eng", "-disposition:s:0", "forced",
		"-metadata:s:s:1", "language=fra", "-disposition:s:1", "default+hearing_impaired", video)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate media: %v: %s", err, output)
	}
	info, err := prober.Probe(t.Context(), video)
	if err != nil {
		t.Fatal(err)
	}
	want := MediaInfo{Width: 64, Height: 48, Codec: "ffv1", BitDepth: 8, Container: "matroska,webm", RuntimeSeconds: 1,
		SubtitleStreams: []SubtitleStream{
			{Index: 1, Language: "eng", Codec: "subrip", Forced: true},
			{Index: 2, Language: "fra", Codec: "subrip", Default: true, HearingImpaired: true},
		}}
	if !reflect.DeepEqual(info, want) {
		t.Fatalf("probe = %+v, want %+v", info, want)
	}
}

// TestFFprobeGeneratedAudioChaptersAndHDR checks the IMP-014 fields against
// a real ffprobe: a 10-bit PQ video, two audio streams and two chapters.
func TestFFprobeGeneratedAudioChaptersAndHDR(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	prober := FindFFprobe()
	if err != nil || prober == nil {
		t.Skip("requires ffmpeg and ffprobe")
	}
	dir := t.TempDir()
	chapters := filepath.Join(dir, "chapters.txt")
	if err := os.WriteFile(chapters, []byte(";FFMETADATA1\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=1000\ntitle=Opening\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=1000\nEND=2000\ntitle=End\n"), 0600); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(dir, "example.mkv")
	cmd := exec.CommandContext(t.Context(), ffmpeg, "-v", "error",
		"-f", "lavfi", "-i", "color=size=64x48:rate=1", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-f", "ffmetadata", "-i", chapters,
		"-map", "0:v", "-map", "1:a", "-map", "1:a", "-map_chapters", "2", "-t", "2",
		"-c:v", "ffv1", "-pix_fmt", "yuv420p10le", "-vf", "setparams=color_trc=smpte2084:color_primaries=bt2020:colorspace=bt2020nc",
		"-c:a", "flac", "-ac:a:0", "2", "-ac:a:1", "1",
		"-metadata:s:a:0", "language=eng", "-disposition:a:0", "default", "-metadata:s:a:1", "language=jpn", "-disposition:a:1", "0", video)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate media: %v: %s", err, output)
	}
	info, err := prober.Probe(t.Context(), video)
	if err != nil {
		t.Fatal(err)
	}
	if info.BitDepth != 10 || info.HDR != "HDR10" || info.RuntimeSeconds < 1.9 || len(info.Chapters) != 2 || info.Chapters[0].Title != "Opening" ||
		info.Chapters[1].StartSeconds != 1 {
		t.Fatalf("probe = %+v", info)
	}
	wantAudio := []AudioStream{{Index: 1, Codec: "flac", Channels: 2, Language: "eng", Default: true}, {Index: 2, Codec: "flac", Channels: 1, Language: "jpn"}}
	if !reflect.DeepEqual(info.AudioStreams, wantAudio) {
		t.Fatalf("audio = %+v, want %+v", info.AudioStreams, wantAudio)
	}
}
