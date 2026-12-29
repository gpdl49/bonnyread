package libraryscan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cespare/xxhash/v2"
)

// ProbeSchemaVersion is the VideoProber output version. Bumping it makes
// cached results stale, and they are probed again when next read (IMP-012).
// Version 2 added the container, runtime, chapters, bit depth, HDR format
// and audio streams (IMP-014).
const ProbeSchemaVersion = 2

// MediaInfo is the VideoProber output (IMP-014). Width, Height, Codec,
// BitDepth and HDR describe the first video stream.
type MediaInfo struct {
	Width, Height int
	Codec         string
	// BitDepth is the first video stream's bits per sample, 0 when unknown.
	BitDepth int `json:",omitempty"`
	// HDR is the first video stream's HDR format: "DV", "DV HDR10",
	// "HDR10", "HLG" or "" for SDR or unknown. HDR10+ needs frame side data
	// and is not detected.
	HDR string `json:",omitempty"`
	// Container is ffprobe's format name, for example "matroska,webm".
	Container       string        `json:",omitempty"`
	RuntimeSeconds  float64       `json:",omitempty"`
	AudioStreams    []AudioStream `json:",omitempty"`
	SubtitleStreams []SubtitleStream
	Chapters        []Chapter `json:",omitempty"`
}

// AudioStream uses the container-wide stream index and ffprobe codec name.
type AudioStream struct {
	Index    int
	Codec    string
	Channels int
	Language string
	Default  bool `json:",omitempty"`
}

// Chapter is one chapter mark.
type Chapter struct {
	StartSeconds, EndSeconds float64
	Title                    string `json:",omitempty"`
}

// SubtitleStream uses the container-wide stream index and ffprobe codec name.
type SubtitleStream struct {
	Index                            int
	Language, Codec                  string
	Forced, Default, HearingImpaired bool
}

// Prober reads media information from a file. path is absolute.
type Prober interface {
	Probe(ctx context.Context, path string) (MediaInfo, error)
}

// Resolution maps a probed frame size onto the quality resolutions, as the
// Arr media-info augmenter does: the width decides for letterboxed films.
// It returns 0 when the size is unknown.
func (info MediaInfo) Resolution() int {
	switch w, h := info.Width, info.Height; {
	case w <= 0 && h <= 0:
		return 0
	case w >= 3200 || h >= 2100:
		return 2160
	case w >= 1800 || h >= 1000:
		return 1080
	case w >= 1200 || h >= 700:
		return 720
	case w >= 1000 || h >= 560:
		return 576
	default:
		return 480
	}
}

// ContentKey identifies a file's content for the probe cache (IMP-011):
// "<device>:<inode>:<size>:<mtime_ns>" where the walk saw a stable inode,
// else "h:<size>:<mtime_ns>:<xxhash>" over the first, middle and last MiB,
// read from path (absolute).
func ContentKey(path string, entry Entry) (string, error) {
	if entry.Key != "" {
		return fmt.Sprintf("%s:%d:%d", entry.Key, entry.Size, entry.MtimeNs), nil
	}
	if !filepath.IsAbs(path) {
		return "", errors.New("content key path is not absolute")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	const chunk = 1 << 20
	digest := xxhash.New()
	offsets := []int64{0}
	if entry.Size > chunk {
		offsets = append(offsets, entry.Size/2-chunk/2, entry.Size-chunk)
	}
	for _, offset := range offsets {
		if _, err := io.Copy(digest, io.NewSectionReader(file, max(offset, 0), chunk)); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("h:%d:%d:%016x", entry.Size, entry.MtimeNs, digest.Sum64()), nil
}

// probeTimeout bounds one ffprobe run.
const probeTimeout = 30 * time.Second

// FFprobe runs an ffprobe executable. It only reads the file.
type FFprobe struct{ Executable string }

// FindFFprobe returns an ffprobe prober when ffprobe is on PATH, else nil.
func FindFFprobe() Prober {
	executable, err := exec.LookPath("ffprobe")
	if err != nil {
		return nil
	}
	return FFprobe{Executable: executable}
}

func (p FFprobe) Probe(ctx context.Context, path string) (MediaInfo, error) {
	if !filepath.IsAbs(path) {
		return MediaInfo{}, errors.New("probe path is not absolute")
	}
	data, err := p.run(ctx, path, false)
	if err != nil {
		return MediaInfo{}, err
	}
	if !hasStreams(data) {
		// A deep second pass only when the first finds no streams (IMP-013).
		if data, err = p.run(ctx, path, true); err != nil {
			return MediaInfo{}, err
		}
	}
	return decodeProbe(data)
}

// probeEntries are the ffprobe fields MediaInfo reads.
const probeEntries = "format=format_name,duration:" +
	"stream=index,codec_type,codec_name,width,height,channels,bits_per_raw_sample,pix_fmt,color_transfer,color_primaries:" +
	"stream_tags=language:stream_disposition=forced,default,hearing_impaired:stream_side_data=side_data_type:" +
	"chapter=start_time,end_time:chapter_tags=title"

func (p FFprobe) run(ctx context.Context, path string, deep bool) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	args := []string{"-v", "error"}
	if deep {
		args = append(args, "-analyzeduration", "100M", "-probesize", "100M")
	}
	// The file: protocol keeps ffprobe from reading a name as another
	// protocol or a concat list.
	args = append(args, "-show_entries", probeEntries, "-of", "json", "file:"+path)
	cmd := exec.CommandContext(ctx, p.Executable, args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func hasStreams(data []byte) bool {
	var parsed struct {
		Streams []json.RawMessage `json:"streams"`
	}
	return json.Unmarshal(data, &parsed) == nil && len(parsed.Streams) > 0
}

func decodeProbe(data []byte) (MediaInfo, error) {
	var parsed struct {
		Format struct {
			Name     string `json:"format_name"`
			Duration string `json:"duration"`
		} `json:"format"`
		Chapters []struct {
			Start string `json:"start_time"`
			End   string `json:"end_time"`
			Tags  struct {
				Title string `json:"title"`
			} `json:"tags"`
		} `json:"chapters"`
		Streams []struct {
			Index *int   `json:"index"`
			Type  string `json:"codec_type"`
			Tags  struct {
				Language string `json:"language"`
			} `json:"tags"`
			Disposition struct {
				Forced          int `json:"forced"`
				Default         int `json:"default"`
				HearingImpaired int `json:"hearing_impaired"`
			} `json:"disposition"`
			Width          int    `json:"width"`
			Height         int    `json:"height"`
			CodecName      string `json:"codec_name"`
			Channels       int    `json:"channels"`
			BitsPerSample  string `json:"bits_per_raw_sample"`
			PixelFormat    string `json:"pix_fmt"`
			ColorTransfer  string `json:"color_transfer"`
			ColorPrimaries string `json:"color_primaries"`
			SideData       []struct {
				Type string `json:"side_data_type"`
			} `json:"side_data_list"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return MediaInfo{}, err
	}
	var info MediaInfo
	info.Container = parsed.Format.Name
	info.RuntimeSeconds = seconds(parsed.Format.Duration)
	for _, chapter := range parsed.Chapters {
		info.Chapters = append(info.Chapters, Chapter{StartSeconds: seconds(chapter.Start), EndSeconds: seconds(chapter.End), Title: chapter.Tags.Title})
	}
	var foundVideo bool
	for _, stream := range parsed.Streams {
		// Older v:0 output contains a single video with no codec_type.
		if stream.Type == "" && len(parsed.Streams) == 1 && (stream.Width > 0 || stream.Height > 0) {
			stream.Type = "video"
		}
		switch stream.Type {
		case "video":
			if !foundVideo {
				info.Width, info.Height, info.Codec = stream.Width, stream.Height, stream.CodecName
				info.BitDepth = bitDepth(stream.BitsPerSample, stream.PixelFormat)
				dolbyVision := false
				for _, side := range stream.SideData {
					dolbyVision = dolbyVision || strings.Contains(strings.ToLower(side.Type), "dovi")
				}
				info.HDR = hdrFormat(dolbyVision, stream.ColorTransfer)
				foundVideo = true
			}
		case "audio":
			if stream.Index == nil || *stream.Index < 0 {
				return MediaInfo{}, errors.New("invalid audio stream index")
			}
			lang := stream.Tags.Language
			if lang == "" {
				lang = "und"
			}
			info.AudioStreams = append(info.AudioStreams, AudioStream{Index: *stream.Index, Codec: stream.CodecName,
				Channels: stream.Channels, Language: lang, Default: stream.Disposition.Default != 0})
		case "subtitle":
			if stream.Index == nil || *stream.Index < 0 {
				return MediaInfo{}, errors.New("invalid subtitle stream index")
			}
			lang := stream.Tags.Language
			if lang == "" {
				lang = "und"
			}
			info.SubtitleStreams = append(info.SubtitleStreams, SubtitleStream{
				Index: *stream.Index, Language: lang, Codec: stream.CodecName,
				Forced: stream.Disposition.Forced != 0, Default: stream.Disposition.Default != 0,
				HearingImpaired: stream.Disposition.HearingImpaired != 0,
			})
		}
	}
	if !foundVideo {
		return MediaInfo{}, errors.New("no video stream")
	}
	return info, nil
}

func seconds(text string) float64 {
	value, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
	if err != nil || value < 0 {
		return 0
	}
	return value
}

// bitDepth reads bits_per_raw_sample, falling back to the pixel format
// ("yuv420p10le" is 10 bits; other planar YUV formats are 8).
func bitDepth(bits, pixelFormat string) int {
	if value, err := strconv.Atoi(bits); err == nil && value > 0 {
		return value
	}
	format := strings.ToLower(pixelFormat)
	for _, depth := range []int{16, 14, 12, 10, 9} {
		if strings.Contains(format, "p"+strconv.Itoa(depth)) {
			return depth
		}
	}
	if strings.HasPrefix(format, "yuv") || strings.HasPrefix(format, "nv12") {
		return 8
	}
	return 0
}

// hdrFormat names the HDR format from a Dolby Vision configuration record
// and the transfer characteristic: PQ (smpte2084) is HDR10, ARIB STD-B67 is
// HLG.
func hdrFormat(dolbyVision bool, transfer string) string {
	base := ""
	switch strings.ToLower(transfer) {
	case "smpte2084":
		base = "HDR10"
	case "arib-std-b67":
		base = "HLG"
	}
	switch {
	case dolbyVision && base != "":
		return "DV " + base
	case dolbyVision:
		return "DV"
	}
	return base
}
