// Package quality is the canonical quality catalogue of the video family
// (EVL-031) and the one Derive table that maps parsed axes to a quality id
// (EVL-032). Ids are the PCD canonical names (D9). The package depends on no
// library or storage code (EVL-003).
package quality

import "slices"

// Family is a quality family (EVL-031).
type Family string

const Video Family = "video"

// Unknown is the id of a release whose axes name no quality.
const Unknown = "Unknown"

// Quality is one named point of the video axis space.
type Quality struct {
	ID         string `json:"id"`
	Source     string `json:"source"`
	Resolution int    `json:"resolution"`
	Modifier   string `json:"modifier"`
}

// movieQualities lists the movie qualities worst first, in the default order of the
// Radarr quality definitions. A profile's own item order decides ranking;
// this order is only the default for new profiles and the UI.
var movieQualities = []Quality{
	{Unknown, "unknown", 0, "none"},
	{"WORKPRINT", "workprint", 0, "none"},
	{"CAM", "cam", 0, "none"},
	{"TELESYNC", "telesync", 0, "none"},
	{"TELECINE", "telecine", 0, "none"},
	{"REGIONAL", "dvd", 480, "regional"},
	{"DVDSCR", "dvd", 480, "screener"},
	{"SDTV", "television", 480, "none"},
	{"DVD", "dvd", 480, "none"},
	{"DVD-R", "dvd", 480, "none"},
	{"WEBDL-480p", "web_dl", 480, "none"},
	{"WEBRip-480p", "webrip", 480, "none"},
	{"Bluray-480p", "bluray", 480, "none"},
	{"Bluray-576p", "bluray", 576, "none"},
	{"HDTV-720p", "television", 720, "none"},
	{"WEBDL-720p", "web_dl", 720, "none"},
	{"WEBRip-720p", "webrip", 720, "none"},
	{"Bluray-720p", "bluray", 720, "none"},
	{"HDTV-1080p", "television", 1080, "none"},
	{"WEBDL-1080p", "web_dl", 1080, "none"},
	{"WEBRip-1080p", "webrip", 1080, "none"},
	{"Bluray-1080p", "bluray", 1080, "none"},
	{"Remux-1080p", "bluray", 1080, "remux"},
	{"HDTV-2160p", "television", 2160, "none"},
	{"WEBDL-2160p", "web_dl", 2160, "none"},
	{"WEBRip-2160p", "webrip", 2160, "none"},
	{"Bluray-2160p", "bluray", 2160, "none"},
	{"Remux-2160p", "bluray", 2160, "remux"},
	{"BR-DISK", "bluray", 1080, "brdisk"},
	{"Raw-HD", "television", 1080, "rawhd"},
}

// Movie returns the movie qualities worst first.
func Movie() []Quality { return slices.Clone(movieQualities) }

// Lookup returns the movie quality with id.
func Lookup(id string) (Quality, bool) {
	index := slices.IndexFunc(movieQualities, func(q Quality) bool { return q.ID == id })
	if index < 0 {
		return Quality{}, false
	}
	return movieQualities[index], true
}

// Derive maps the axes the runtime movie parser reports (its source names:
// bluray, webdl, webrip, hdtv, dvd, cam, telesync, telecine, workprint; its
// modifiers: none, regional, screener, remux, brdisk, rawhd) to a quality id,
// following the Radarr QualityParser resolution tables. Sonarr's
// "Bluray-1080p Remux" and Radarr's "Remux-1080p" are one id, as are both
// Raw-HD spellings (EVL-032).
func Derive(source string, resolution int, modifier string) string {
	switch modifier {
	case "brdisk":
		return "BR-DISK"
	case "rawhd":
		return "Raw-HD"
	case "remux":
		if resolution >= 2160 {
			return "Remux-2160p"
		}
		return "Remux-1080p"
	case "regional":
		return "REGIONAL"
	case "screener":
		return "DVDSCR"
	}
	switch source {
	case "bluray":
		switch {
		case resolution >= 2160:
			return "Bluray-2160p"
		case resolution >= 1080:
			return "Bluray-1080p"
		case resolution >= 720:
			return "Bluray-720p"
		case resolution >= 576:
			return "Bluray-576p"
		case resolution > 0:
			return "Bluray-480p"
		}
	case "webdl", "webrip":
		prefix := "WEBDL-"
		if source == "webrip" {
			prefix = "WEBRip-"
		}
		switch {
		case resolution >= 2160:
			return prefix + "2160p"
		case resolution >= 1080:
			return prefix + "1080p"
		case resolution >= 720:
			return prefix + "720p"
		case resolution > 0:
			return prefix + "480p"
		}
	case "hdtv":
		switch {
		case resolution >= 2160:
			return "HDTV-2160p"
		case resolution >= 1080:
			return "HDTV-1080p"
		case resolution >= 720:
			return "HDTV-720p"
		case resolution > 0:
			return "SDTV"
		}
	case "dvd":
		return "DVD"
	case "cam":
		return "CAM"
	case "telesync":
		return "TELESYNC"
	case "telecine":
		return "TELECINE"
	case "workprint":
		return "WORKPRINT"
	}
	return Unknown
}
