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

// MediaInfo is what a prober reports about a video file's first video
// stream (IMP-014, reduced to what quality derivation uses).
type MediaInfo struct {
	Width, Height int
	Codec         string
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
	cmd := exec.CommandContext(ctx, p.Executable, "-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=width,height,codec_name", "-of", "json", "file:"+path)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return MediaInfo{}, err
	}
	var parsed struct {
		Streams []struct {
			Width     int    `json:"width"`
			Height    int    `json:"height"`
			CodecName string `json:"codec_name"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		return MediaInfo{}, err
	}
	if len(parsed.Streams) == 0 {
		return MediaInfo{}, errors.New("no video stream")
	}
	stream := parsed.Streams[0]
	return MediaInfo{Width: stream.Width, Height: stream.Height, Codec: stream.CodecName}, nil
}
