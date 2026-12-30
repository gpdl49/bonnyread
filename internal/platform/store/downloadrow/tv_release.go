package downloadrow

import (
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"strings"
)

// TVReleaseIndexer returns the indexer ID in "managed:<indexer>:<key>".
func TVReleaseIndexer(release model.Release) (string, bool) {
	raw, managed := strings.CutPrefix(release.ID, "managed:")
	indexerID, key, _ := strings.Cut(raw, ":")
	usenet := release.Protocol == "" || release.Protocol == model.ProtocolUsenet
	return indexerID, managed && usenet && indexerID != "" && key != "" && release.Title != "" && release.NZBURL != ""
}
