package acquisition

import "github.com/gpdl49/bonnyread/internal/domain/releaseparser"

// ReleaseIDs reads both provider attribute spellings, which vary by indexer.
func ReleaseIDs(attributes map[string]string, provider string) []string {
	first := releaseparser.NormalizeExternalID(provider, attributes[provider+"id"])
	second := releaseparser.NormalizeExternalID(provider, attributes[provider])
	var ids []string
	if first != "" {
		ids = append(ids, first)
	}
	if second != "" && second != first {
		ids = append(ids, second)
	}
	return ids
}
