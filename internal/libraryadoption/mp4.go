package libraryadoption

import (
	"encoding/binary"
	"io"
	"strings"
)

const (
	maxMP4Boxes = 256
	maxMP4Keys  = 64 << 10
)

type mp4Box struct {
	kind       string
	start, end int64
}

// mp4IDs reads the movie-level mdta key table and item list. It only reads
// headers and recognized text tags, even when media data precedes the metadata.
func mp4IDs(file io.ReaderAt, size int64) []string {
	budget := maxMP4Boxes
	var ids metadata
	var visit func(mp4Box)
	visit = func(box mp4Box) {
		switch box.kind {
		case "moov", "udta":
			walkMP4(file, box.start, box.end, &budget, visit)
		case "meta":
			if box.end-box.start < 4 {
				return
			}
			var keys []string
			var items mp4Box
			walkMP4(file, box.start+4, box.end, &budget, func(child mp4Box) {
				switch child.kind {
				case "keys":
					keys = mp4Keys(file, child)
				case "ilst":
					items = child
				}
			})
			walkMP4(file, items.start, items.end, &budget, func(item mp4Box) {
				key := binary.BigEndian.Uint32([]byte(item.kind))
				if key == 0 || uint64(key) > uint64(len(keys)) || keys[key-1] == "" {
					return
				}
				walkMP4(file, item.start, item.end, &budget, func(value mp4Box) {
					length := value.end - value.start
					if value.kind != "data" || length < 9 || length > 128 {
						return
					}
					var data [128]byte
					if _, err := file.ReadAt(data[:length], value.start); err != nil || binary.BigEndian.Uint32(data[:4]) != 1 {
						return
					}
					id := ExternalID(keys[key-1] + ":" + string(data[8:length]))
					if id != "" {
						ids.merge(metadata{ids: []string{id}})
					}
				})
			})
		}
	}
	walkMP4(file, 0, size, &budget, visit)
	return ids.ids
}

func walkMP4(file io.ReaderAt, start, end int64, budget *int, visit func(mp4Box)) {
	var header [16]byte
	for end-start >= 8 && *budget > 0 {
		*budget = *budget - 1
		if _, err := file.ReadAt(header[:8], start); err != nil {
			return
		}
		length := uint64(binary.BigEndian.Uint32(header[:4]))
		headerLength := int64(8)
		switch length {
		case 0:
			length = uint64(end - start)
		case 1:
			if end-start < 16 {
				return
			}
			if _, err := file.ReadAt(header[8:], start+8); err != nil {
				return
			}
			length = binary.BigEndian.Uint64(header[8:])
			headerLength = 16
		}
		if length < uint64(headerLength) || length > uint64(end-start) {
			return
		}
		next := start + int64(length)
		visit(mp4Box{kind: string(header[4:8]), start: start + headerLength, end: next})
		start = next
	}
}

func mp4Keys(file io.ReaderAt, box mp4Box) []string {
	length := box.end - box.start
	if length < 8 || length > maxMP4Keys {
		return nil
	}
	data := make([]byte, length)
	if _, err := file.ReadAt(data, box.start); err != nil {
		return nil
	}
	count := binary.BigEndian.Uint32(data[4:8])
	data = data[8:]
	if uint64(count) > uint64(len(data)/8) {
		return nil
	}
	keys := make([]string, count)
	for i := range keys {
		if len(data) < 8 {
			return nil
		}
		entryLength := uint64(binary.BigEndian.Uint32(data[:4]))
		if entryLength < 8 || entryLength > uint64(len(data)) {
			return nil
		}
		if string(data[4:8]) == "mdta" {
			switch strings.ToLower(string(data[8:entryLength])) {
			case "tmdb", "tmdbid", "tmdb_id":
				keys[i] = "tmdb"
			case "imdb", "imdbid", "imdb_id":
				keys[i] = "imdb"
			}
		}
		data = data[entryLength:]
	}
	return keys
}
