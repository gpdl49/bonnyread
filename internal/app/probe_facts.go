package app

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"golang.org/x/text/language"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/facts"
	"github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/proberesult"
)

// cachedProbe returns a library file's cached probe result without probing
// or touching the filesystem: the ContentKey of a file with a stable inode
// is its stored file key, size and mtime (IMP-011). It returns nil when the
// file has no stable key or no current result is cached.
func cachedProbe(ctx context.Context, client *ent.Client, file *ent.CatalogFile) *libraryscan.MediaInfo {
	if file == nil || file.FileKey == nil || *file.FileKey == "" {
		return nil
	}
	key, err := libraryscan.ContentKey("", libraryscan.Entry{Key: *file.FileKey, Size: file.SizeBytes, MtimeNs: file.MtimeNs})
	if err != nil {
		return nil
	}
	row, err := client.ProbeResult.Query().Where(proberesult.ContentKeyEQ(key)).Only(ctx)
	if err != nil || row.SchemaVersion < libraryscan.ProbeSchemaVersion {
		return nil
	}
	var info libraryscan.MediaInfo
	if json.Unmarshal(row.Result, &info) != nil {
		return nil
	}
	return &info
}

// probeFacts converts a VideoProber result for condition facts.
func probeFacts(info libraryscan.MediaInfo) facts.Probe {
	p := facts.Probe{VideoCodec: info.Codec, BitDepth: info.BitDepth, HDR: info.HDR, Container: info.Container,
		Video: info.Codec != "" || info.Width > 0}
	for _, stream := range info.AudioStreams {
		p.Audio = append(p.Audio, facts.ProbeAudio{Codec: stream.Codec, Channels: stream.Channels})
	}
	return p
}

// namingVideoCodecs and namingAudioCodecs are the display names of the
// {MediaInfo VideoCodec} and {MediaInfo AudioCodec} tokens, as Radarr's
// media info formatter writes them for ffprobe codec names. Without the
// encoder library, h264 and hevc render as h264 and h265, not x264/x265.
var (
	namingVideoCodecs = map[string]string{
		"h264": "h264", "hevc": "h265", "av1": "AV1", "vp9": "VP9", "mpeg2video": "MPEG2", "vc1": "VC1", "mpeg4": "MPEG4",
	}
	namingAudioCodecs = map[string]string{
		"aac": "AAC", "ac3": "AC3", "eac3": "EAC3", "dts": "DTS", "truehd": "TrueHD", "flac": "FLAC", "opus": "Opus",
		"mp3": "MP3", "mp2": "MP2", "vorbis": "Vorbis", "alac": "ALAC",
	}
)

// namingMediaInfo formats a probe for the {MediaInfo …} tokens. The audio
// codec and channels are the default audio stream's, else the first's.
func namingMediaInfo(info libraryscan.MediaInfo) *naming.MediaInfo {
	out := &naming.MediaInfo{VideoBitDepth: info.BitDepth, VideoDynamicRangeType: info.HDR}
	if codec, ok := namingVideoCodecs[strings.ToLower(info.Codec)]; ok {
		out.VideoCodec = codec
	} else {
		out.VideoCodec = strings.ToUpper(info.Codec)
	}
	if info.HDR != "" {
		out.VideoDynamicRange = "HDR"
	}
	if len(info.AudioStreams) > 0 {
		main := info.AudioStreams[0]
		for _, stream := range info.AudioStreams {
			if stream.Default {
				main = stream
				break
			}
		}
		codec := strings.ToLower(main.Codec)
		switch {
		case strings.HasPrefix(codec, "pcm_"):
			out.AudioCodec = "PCM"
		case namingAudioCodecs[codec] != "":
			out.AudioCodec = namingAudioCodecs[codec]
		default:
			out.AudioCodec = strings.ToUpper(codec)
		}
		out.AudioChannels = audioChannels(main.Channels)
	}
	for _, stream := range info.AudioStreams {
		out.AudioLanguages = append(out.AudioLanguages, twoLetter(stream.Language))
	}
	for _, stream := range info.SubtitleStreams {
		out.SubtitleLanguages = append(out.SubtitleLanguages, twoLetter(stream.Language))
	}
	return out
}

// audioChannels writes a channel count as a layout: 2 is "2.0", 6 is "5.1"
// and 8 is "7.1".
func audioChannels(channels int) string {
	switch {
	case channels <= 0:
		return ""
	case channels <= 2:
		return strconv.Itoa(channels) + ".0"
	default:
		return strconv.Itoa(channels-1) + ".1"
	}
}

// bibliographic maps the ISO 639-2/B codes Matroska tags often carry to
// their terminology (639-2/T) codes, which the language package parses.
var bibliographic = map[string]string{
	"alb": "sqi", "arm": "hye", "baq": "eus", "bur": "mya", "chi": "zho", "cze": "ces", "dut": "nld", "fre": "fra",
	"geo": "kat", "ger": "deu", "gre": "ell", "ice": "isl", "mac": "mkd", "mao": "mri", "may": "msa", "per": "fas",
	"rum": "ron", "slo": "slk", "tib": "bod", "wel": "cym",
}

// twoLetter maps an ffprobe ISO 639-2 language tag to its ISO 639-1 code
// for the naming tokens; "und" and unknown tags become "".
func twoLetter(tag string) string {
	tag = strings.ToLower(strings.TrimSpace(tag))
	if alias, ok := bibliographic[tag]; ok {
		tag = alias
	}
	base, err := language.ParseBase(tag)
	if err != nil || tag == "" || tag == "und" {
		return ""
	}
	return base.String()
}

// withProbe overlays a library file's cached probe on an incumbent's facts,
// so custom-format conditions on codec, HDR, bit depth, audio and container
// read what the file holds rather than only its name (EVL-009, IMP-014).
// Evaluation never probes: a file not probed yet keeps its name facts.
func withProbe(ctx context.Context, client *ent.Client, file *ent.CatalogFile, incumbent *evaluate.Incumbent) *libraryscan.MediaInfo {
	info := cachedProbe(ctx, client, file)
	if info != nil {
		incumbent.Facts = facts.ApplyProbe(incumbent.Facts, probeFacts(*info))
	}
	return info
}

// fileMediaInfo is the {MediaInfo …} naming input of a library file, nil
// when it has no cached probe.
func fileMediaInfo(ctx context.Context, client *ent.Client, file *ent.CatalogFile) *naming.MediaInfo {
	if info := cachedProbe(ctx, client, file); info != nil {
		return namingMediaInfo(*info)
	}
	return nil
}
