package metainfo

import (
	"bufio"
	"bytes"
	"strings"

	strict "github.com/jackpal/bencode-go"
)

// File is one file a torrent declares, in metainfo order. Path is
// slash-separated and starts with the torrent name for multi-file torrents.
type File struct {
	Index  int
	Path   string
	Length int64
}

// Files lists the files of valid v1 metainfo, the file list the grab-time
// content checkpoint reads (05-downloads DLD-063). Invalid metainfo returns
// ErrInvalid, like Identify.
func Files(data []byte) ([]File, error) {
	if _, err := Identify(bytes.NewReader(data)); err != nil {
		return nil, err
	}
	decoder := strict.NewDecoderWithOptions(bufio.NewReader(bytes.NewReader(data)), strict.Options{
		Strict: true, MaxStringLength: int64(len(data)), MaxDepth: 32,
	})
	root, err := decoder.Decode()
	if err != nil {
		return nil, ErrInvalid
	}
	dict, _ := root.(map[string]any)
	info, _ := dict["info"].(map[string]any)
	name, _ := info["name"].(string)
	if length, single := info["length"].(int64); single {
		return []File{{Index: 0, Path: name, Length: length}}, nil
	}
	rows, _ := info["files"].([]any)
	out := make([]File, 0, len(rows))
	for i, row := range rows {
		file, _ := row.(map[string]any)
		length, _ := file["length"].(int64)
		parts, _ := segments(file["path"])
		out = append(out, File{Index: i, Path: name + "/" + strings.Join(parts, "/"), Length: length})
	}
	return out, nil
}
