package libraryscan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"time"
)

// MediaInfo describes the first video stream and all embedded subtitle streams.
type MediaInfo struct {
	Width, Height   int
	Codec           string
	SubtitleStreams []SubtitleStream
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
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	// The file: protocol keeps ffprobe from reading a name as another
	// protocol or a concat list.
	cmd := exec.CommandContext(ctx, p.Executable, "-v", "error", "-show_entries",
		"stream=index,codec_type,width,height,codec_name:stream_tags=language:stream_disposition=forced,default,hearing_impaired", "-of", "json", "file:"+path)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return MediaInfo{}, err
	}
	return decodeProbe(out.Bytes())
}

func decodeProbe(data []byte) (MediaInfo, error) {
	var parsed struct {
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
			Width     int    `json:"width"`
			Height    int    `json:"height"`
			CodecName string `json:"codec_name"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return MediaInfo{}, err
	}
	var info MediaInfo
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
				foundVideo = true
			}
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
