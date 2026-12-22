package libraryscan

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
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
	want := MediaInfo{Width: 1920, Height: 800, Codec: "h264", SubtitleStreams: []SubtitleStream{
		{Index: 0, Codec: "ass", Language: "eng", Forced: true},
		{Index: 4, Codec: "subrip", Language: "und", Default: true},
		{Index: 5, Codec: "hdmv_pgs_subtitle", Language: "jpn", HearingImpaired: true},
		{Index: 6, Codec: "dvd_subtitle", Language: "und"},
	}}
	if !reflect.DeepEqual(info, want) {
		t.Fatalf("probe = %+v, want %+v", info, want)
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
	want := MediaInfo{Width: 64, Height: 48, Codec: "ffv1", SubtitleStreams: []SubtitleStream{
		{Index: 1, Language: "eng", Codec: "subrip", Forced: true},
		{Index: 2, Language: "fra", Codec: "subrip", Default: true, HearingImpaired: true},
	}}
	if !reflect.DeepEqual(info, want) {
		t.Fatalf("probe = %+v, want %+v", info, want)
	}
}
