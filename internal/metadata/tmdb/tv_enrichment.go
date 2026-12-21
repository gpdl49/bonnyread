package tmdb

import "strings"

// TVEnrichment is the series data TMDb contributes under MET-015.
type TVEnrichment struct {
	Posters        []Image
	Fanart         []Image
	Logos          []Image
	Rating         *Rating // nil when there is no usable vote average
	Certifications []ContentRating
	ExternalIDs    TVExternalIDs
}

// TVExternalIDs holds the IMDb link and the TVDB series cross-check.
// An empty IMDb ID or a zero TVDB ID indicates an absent link.
type TVExternalIDs struct {
	IMDbID string
	TVDBID int64
}

// Enrichment normalizes a fetched TV record for the series assembler. It keeps
// every nonempty certification with its country so the caller can choose a region.
func (tv TV) Enrichment() TVEnrichment {
	result := TVEnrichment{
		Posters: tvImages(tv.Images.Posters, tv.PosterPath),
		Fanart:  tvImages(tv.Images.Backdrops, tv.BackdropPath),
		Logos:   tvImages(tv.Images.Logos, ""),
		ExternalIDs: TVExternalIDs{
			IMDbID: strings.TrimSpace(tv.ExternalIDs.IMDbID),
			TVDBID: max(0, tv.ExternalIDs.TVDBID),
		},
	}
	if tv.VoteCount > 0 && tv.VoteAverage >= 0 && tv.VoteAverage <= 10 {
		rating := tv.Rating
		result.Rating = &rating
	}
	for _, certification := range tv.ContentRatings.Results {
		certification.Country = strings.ToUpper(strings.TrimSpace(certification.Country))
		certification.Rating = strings.TrimSpace(certification.Rating)
		if len(certification.Country) == 2 && certification.Rating != "" {
			result.Certifications = append(result.Certifications, certification)
		}
	}
	return result
}

// tvImages keeps the order and metadata from the images endpoint. A path from
// series details can fill in a primary image omitted by the image language filter.
func tvImages(images []Image, primaryPath string) []Image {
	var result []Image
	seen := make(map[string]bool, len(images))
	for _, image := range images {
		image.FilePath = strings.TrimSpace(image.FilePath)
		if image.FilePath != "" && !seen[image.FilePath] {
			result = append(result, image)
			seen[image.FilePath] = true
		}
	}
	if primaryPath = strings.TrimSpace(primaryPath); primaryPath != "" && !seen[primaryPath] {
		result = append(result, Image{FilePath: primaryPath})
	}
	return result
}
