package facts

import (
	"slices"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
)

// Probe is what a media probe observed in a file (06-import.md IMP-014), in
// prober terms: ffprobe codec and format names and the VideoProber HDR
// format. The zero value observed nothing.
type Probe struct {
	VideoCodec string // ffprobe codec_name of the first video stream
	BitDepth   int    // 0 when unknown
	// HDR is "DV", "DV HDR10", "DV HDR10+", "HDR10", "HDR10+", "HLG" or ""
	// for SDR.
	HDR       string
	Container string // ffprobe format_name, such as "matroska,webm"
	Audio     []ProbeAudio
	// Video is false when the probe found no video stream; then the video
	// facts are left as the name gave them.
	Video bool
}

// ProbeAudio is one audio stream.
type ProbeAudio struct {
	Codec    string // ffprobe codec_name
	Channels int
}

// probeCodecs maps ffprobe video codec names onto the canonical codec
// values the attribute parser reports. mpeg4 (Xvid or DivX) is not mapped:
// the name tells them apart better.
var probeCodecs = map[string]string{
	"h264": "h264", "hevc": "h265", "av1": "av1", "vp9": "vp9", "mpeg2video": "mpeg2", "vc1": "vc1",
}

// probeHDR maps VideoProber HDR formats onto the parser's HDR values.
var probeHDR = map[string][]string{
	"":          {},
	"DV":        {"dolby_vision"},
	"DV HDR10":  {"dolby_vision", "hdr10"},
	"DV HDR10+": {"dolby_vision", "hdr10plus"},
	"HDR10":     {"hdr10"},
	"HDR10+":    {"hdr10plus"},
	"HLG":       {"hlg"},
	"DV HLG":    {"dolby_vision", "hlg"},
}

// probeAudio maps ffprobe audio codec names onto canonical audio values.
var probeAudio = map[string]string{
	"aac": "aac", "ac3": "ac3", "eac3": "eac3", "dts": "dts", "truehd": "truehd", "flac": "flac",
	"opus": "opus", "mp3": "mp3", "vorbis": "vorbis", "alac": "alac", "mp2": "mp2",
}

// probeContainers maps ffprobe format names onto file container values.
var probeContainers = map[string]string{
	"matroska,webm": "mkv", "mov,mp4,m4a,3gp,3g2,mj2": "mp4", "avi": "avi", "mpegts": "ts",
	"asf": "wmv", "mpeg": "mpg", "flv": "flv", "ogg": "ogg",
}

// ApplyProbe overlays what a probe observed on facts derived from a name
// (EVL-009: each attribute keeps its detection source; media info is
// authoritative over the name for what it measures). Codec, HDR and bit
// depth come from the first video stream; audio lists the distinct audio
// codecs; container comes from the format. A value the probe could not
// classify keeps the name's value.
func ApplyProbe(f cond.Facts, p Probe) cond.Facts {
	if p.Video {
		if codec, ok := probeCodecs[strings.ToLower(p.VideoCodec)]; ok {
			f.Codec = cond.Is(codec)
		}
		if hdr, ok := probeHDR[p.HDR]; ok {
			f.HDR = cond.Is(slices.Clone(hdr))
		}
		if p.BitDepth > 0 {
			f.BitDepth = cond.Is(strconv.Itoa(p.BitDepth))
		}
	}
	if len(p.Audio) > 0 {
		var audio []string
		for _, stream := range p.Audio {
			codec := strings.ToLower(stream.Codec)
			if strings.HasPrefix(codec, "pcm_") {
				codec = "pcm"
			} else if mapped, ok := probeAudio[codec]; ok {
				codec = mapped
			} else {
				continue
			}
			if !slices.Contains(audio, codec) {
				audio = append(audio, codec)
			}
		}
		if audio != nil {
			f.Audio = cond.Is(audio)
		}
	}
	if container, ok := probeContainers[strings.ToLower(p.Container)]; ok {
		f.Container = cond.Is(container)
	}
	return f
}
