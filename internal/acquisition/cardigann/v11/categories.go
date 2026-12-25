package v11

import (
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/acquisition"
)

// newznabCategories is the standard Newznab category tree (ACQ-104), keyed by
// the names that the v11 schema's IndexerCategories allows. A name with a
// slash is a subcategory of the name before it.
var newznabCategories = map[string]int{
	"Console": 1000, "Console/NDS": 1010, "Console/PSP": 1020, "Console/Wii": 1030, "Console/XBox": 1040,
	"Console/XBox 360": 1050, "Console/Wiiware": 1060, "Console/XBox 360 DLC": 1070, "Console/PS3": 1080,
	"Console/Other": 1090, "Console/3DS": 1110, "Console/PS Vita": 1120, "Console/WiiU": 1130,
	"Console/XBox One": 1140, "Console/PS4": 1180,
	"Movies": 2000, "Movies/Foreign": 2010, "Movies/Other": 2020, "Movies/SD": 2030, "Movies/HD": 2040,
	"Movies/UHD": 2045, "Movies/BluRay": 2050, "Movies/3D": 2060, "Movies/DVD": 2070, "Movies/WEB-DL": 2080,
	"Audio": 3000, "Audio/MP3": 3010, "Audio/Video": 3020, "Audio/Audiobook": 3030, "Audio/Lossless": 3040,
	"Audio/Other": 3050, "Audio/Foreign": 3060,
	"PC": 4000, "PC/0day": 4010, "PC/ISO": 4020, "PC/Mac": 4030, "PC/Mobile-Other": 4040, "PC/Games": 4050,
	"PC/Mobile-iOS": 4060, "PC/Mobile-Android": 4070,
	"TV": 5000, "TV/WEB-DL": 5010, "TV/Foreign": 5020, "TV/SD": 5030, "TV/HD": 5040, "TV/UHD": 5045,
	"TV/Other": 5050, "TV/Sport": 5060, "TV/Anime": 5070, "TV/Documentary": 5080,
	"XXX": 6000, "XXX/DVD": 6010, "XXX/WMV": 6020, "XXX/XviD": 6030, "XXX/x264": 6040, "XXX/UHD": 6045,
	"XXX/Pack": 6050, "XXX/ImageSet": 6060, "XXX/Other": 6070, "XXX/SD": 6080, "XXX/WEB-DL": 6090,
	"Books": 7000, "Books/Mags": 7010, "Books/EBook": 7020, "Books/Comics": 7030, "Books/Technical": 7040,
	"Books/Other": 7050, "Books/Foreign": 7060,
	"Other": 8000, "Other/Misc": 8010, "Other/Hashed": 8020,
}

// categoryMapping maps one tracker category key to a Newznab category.
type categoryMapping struct {
	tracker  string
	id       int
	fallback bool // default: true
}

type categoryMap []categoryMapping

// trackerKeys returns the tracker keys for the requested Newznab categories. A
// parent category includes its subcategories. With no match, the
// definition's default categories are searched.
func (m categoryMap) trackerKeys(requested []int) []string {
	var keys []string
	add := func(key string) {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	for _, c := range m {
		if slices.ContainsFunc(requested, func(id int) bool { return c.id == id || id%1000 == 0 && c.id/1000*1000 == id }) {
			add(c.tracker)
		}
	}
	if len(keys) == 0 {
		for _, c := range m {
			if c.fallback {
				add(c.tracker)
			}
		}
	}
	return keys
}

// ids returns the Newznab categories of a tracker key.
func (m categoryMap) ids(key string) []int {
	var ids []int
	for _, c := range m {
		if c.tracker == key && !slices.Contains(ids, c.id) {
			ids = append(ids, c.id)
		}
	}
	return ids
}

// tree returns the mapped categories below their standard parents.
func (m categoryMap) tree() []acquisition.Category {
	names := make(map[int]string, len(newznabCategories))
	for name, id := range newznabCategories {
		names[id] = name
	}
	var ids []int
	for _, c := range m {
		ids = append(ids, c.id, c.id/1000*1000)
	}
	slices.Sort(ids)
	var tree []acquisition.Category
	for _, id := range slices.Compact(ids) {
		name := names[id]
		if !strings.Contains(name, "/") {
			tree = append(tree, acquisition.Category{ID: id, Name: name})
			continue
		}
		parent := &tree[len(tree)-1]
		parent.Children = append(parent.Children, acquisition.Category{ID: id, Name: name})
	}
	return tree
}
