package libraryscan

import (
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"slices"
	"testing"
)

func episodeIDs(episodes []Episode) []int64 {
	ids := make([]int64, 0, len(episodes))
	for _, episode := range episodes {
		ids = append(ids, episode.ItemID)
	}
	return ids
}

func TestIdentifyEpisodes(t *testing.T) {
	standard := &Series{Type: "standard", Episodes: []Episode{
		{ItemID: 1, Season: 1, Number: 1}, {ItemID: 2, Season: 1, Number: 2}, {ItemID: 3, Season: 2, Number: 1},
	}}
	daily := &Series{Type: "daily", Episodes: []Episode{
		{ItemID: 12, Season: 2024, Number: 7, AirDate: "2024-03-05"},
		{ItemID: 10, Season: 2024, Number: 5, AirDate: "2024-03-05"}, {ItemID: 11, Season: 2024, Number: 6, AirDate: "2024-03-06"},
	}}
	anime := &Series{Type: "anime", Episodes: []Episode{
		{ItemID: 20, Season: 1, Number: 12, Absolute: 12}, {ItemID: 21, Season: 2, Number: 1, Absolute: 13},
	}}
	for _, c := range []struct {
		series *Series
		path   string
		want   []int64
	}{
		{standard, "Show/Season 01/Show - S01E02 - Title.mkv", []int64{2}},
		{standard, "Show/Show.S01E01E02.1080p.mkv", []int64{1, 2}},
		{standard, "Show/Season 02/Show - S02E01.mkv", []int64{3}},
		{standard, "Show/Show - S03E01.mkv", nil},
		{standard, "Show/Extras/behind the scenes.mkv", nil},
		{daily, "Talk Show/Talk.Show.2024.03.06.Guest.mkv", []int64{11}},
		{daily, "Talk Show/Talk.Show.2024.03.07.mkv", nil},
		{daily, "Talk Show/Talk.Show.2024.03.05.mkv", nil},
		{daily, "Talk Show/Talk.Show.2024.03.05.Part.1.mkv", []int64{10}},
		{daily, "Talk Show/Talk.Show.2024.03.05.Part.2.mkv", []int64{12}},
		{anime, "Anime/[Group] Anime - 13 [1080p].mkv", []int64{21}},
		{anime, "Anime/Anime - S01E12.mkv", []int64{20}},
	} {
		if got := episodeIDs(IdentifyEpisodes(arr.Engine{}, c.series, c.path)); !slices.Equal(got, c.want) && (len(got) != 0 || len(c.want) != 0) {
			t.Errorf("IdentifyEpisodes(%q) = %v, want %v", c.path, got, c.want)
		}
	}
}

func TestReconcileTVLinksAndUnmaps(t *testing.T) {
	in := Input{Mode: ModeFull, TV: true, NowMs: 1,
		Known: []Known{{ID: 1, ItemID: 7, Path: "Show/Show - S01E01.mkv", Size: 5, MtimeNs: 9, EpisodeIDs: []int64{1}}},
		Series: []Series{{TitleSlotID: 7, Folder: "Show", Type: "standard", Episodes: []Episode{
			{ItemID: 1, ItemSlotID: 100, Season: 1, Number: 1, Covered: true},
			{ItemID: 2, Season: 1, Number: 2},
			{ItemID: 3, Season: 1, Number: 3},
		}}},
		Listing: Listing{Entries: []Entry{
			{Path: "Show/Show - S01E01.mkv", Class: ClassVideo, Size: 5, MtimeNs: 9},
			{Path: "Show/Show - S01E01.proper.mkv", Class: ClassVideo, Size: 6},
			{Path: "Show/Show - S01E02.mkv", Class: ClassVideo, Size: 7},
			{Path: "Show/Show - S01E03.mkv", Class: ClassVideo, Size: 8},
			{Path: "Show/Show - S01E03.copy.mkv", Class: ClassVideo, Size: 8},
			{Path: "New Show/Season 1/New Show - S01E01.mkv", Class: ClassVideo, Size: 9},
			{Path: "loose.mkv", Class: ClassVideo, Size: 1},
		}},
	}
	out := Reconcile(arr.Engine{}, in)
	if len(out.Links) != 1 || out.Links[0].Path != "Show/Show - S01E02.mkv" || out.Links[0].ItemID != 7 ||
		!slices.Equal(out.Links[0].Episodes, []TVLinkEpisode{{ItemID: 2}}) {
		t.Fatalf("links = %+v", out.Links)
	}
	got := map[string]Unmapped{}
	for _, row := range out.Unmapped {
		got[row.Path] = row
	}
	for path, want := range map[string]Unmapped{
		"Show/Show - S01E01.proper.mkv":           {Folder: "Show", Reason: UnmappedItemFolder},
		"Show/Show - S01E03.mkv":                  {Folder: "Show", Reason: UnmappedItemFolder},
		"Show/Show - S01E03.copy.mkv":             {Folder: "Show", Reason: UnmappedItemFolder},
		"New Show/Season 1/New Show - S01E01.mkv": {Folder: "New Show", Reason: UnmappedNewFolder},
		"loose.mkv": {Folder: ".", Reason: UnmappedNewFolder},
	} {
		if row, ok := got[path]; !ok || row.Folder != want.Folder || row.Reason != want.Reason {
			t.Errorf("unmapped %q = %+v, want %+v", path, row, want)
		}
	}
	if len(out.Unmapped) != 5 {
		t.Fatalf("unmapped = %+v", out.Unmapped)
	}

	// The covering file goes missing: its episode is free in the same scan.
	in.Listing.Entries = in.Listing.Entries[1:2]
	out = Reconcile(arr.Engine{}, in)
	if len(out.Missing) != 1 || len(out.Links) != 1 || out.Links[0].Path != "Show/Show - S01E01.proper.mkv" ||
		!slices.Equal(out.Links[0].Episodes, []TVLinkEpisode{{ItemID: 1, ItemSlotID: 100}}) {
		t.Fatalf("after missing: missing %+v links %+v", out.Missing, out.Links)
	}
}
