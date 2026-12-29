package policy

import (
	"bytes"
	"encoding/xml"
	"errors"
	"regexp"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
)

// quotedName is the file name a Usenet subject carries in double quotes,
// as in `[01/12] - "Movie.2024.mkv" yEnc (1/50)`.
var quotedName = regexp.MustCompile(`"([^"/\\]+\.[A-Za-z0-9]{1,10})"`)

// ErrNZB reports an NZB document that could not be read.
var ErrNZB = errors.New("invalid NZB document")

// NZBFiles lists the files an NZB names in its file subjects (DLD-063).
// A subject without a quoted file name is skipped: the checkpoint only
// judges files it can name. Sizes are the sums of the segment bytes.
func NZBFiles(document []byte) ([]dlclient.File, error) {
	var nzb struct {
		Files []struct {
			Subject  string `xml:"subject,attr"`
			Segments []struct {
				Bytes int64 `xml:"bytes,attr"`
			} `xml:"segments>segment"`
		} `xml:"file"`
	}
	decoder := xml.NewDecoder(bytes.NewReader(document))
	decoder.Strict = false
	if err := decoder.Decode(&nzb); err != nil {
		return nil, ErrNZB
	}
	out := make([]dlclient.File, 0, len(nzb.Files))
	for i, file := range nzb.Files {
		match := quotedName.FindStringSubmatch(file.Subject)
		if match == nil {
			continue
		}
		var size int64
		for _, segment := range file.Segments {
			size += max(segment.Bytes, 0)
		}
		out = append(out, dlclient.File{Index: i, Path: match[1], Size: size})
	}
	return out, nil
}
