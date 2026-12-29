package tvimportplan

import (
	"errors"
	"io/fs"
	"reflect"
	"slices"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
)

const (
	packTitle       = "Quill.Harbor.S02.Complete.1080p"
	seriesPath      = "Quill Harbor (2024)"
	thirdSourcePath = packTitle + "/Season 02/S02E03.MP4"
)

var (
	first  = EpisodeRef{ItemID: 301, Number: 1}
	second = EpisodeRef{ItemID: 809, Number: 2}
	third  = EpisodeRef{ItemID: 207, Number: 3}
)

func seasonFixture() (Authorization, Snapshot, []Entry) {
	return Authorization{
		ReleaseTitle: packTitle, TitleSlotID: 61, SeasonID: 24, Season: 2,
		Covered: []EpisodeRef{first, second, third}, Gain: []int64{301, 809, 207},
	}, Snapshot{
		Series:  naming.Series{Type: naming.SeriesStandard, Title: "Quill Harbor", Year: 2024},
		Aliases: []string{"The Quill Docks"}, Season: 2, SeasonID: 24, TitleSlotID: 61,
		Episodes: []Episode{{EpisodeRef: third, Title: "Beacon"}, {EpisodeRef: first, Title: "Low Tide Part 1"}, {EpisodeRef: second, Title: "Low Tide Part 2"}},
		RootID:   "tv-hd", SeriesPath: seriesPath, SeasonFolder: true,
	}, []Entry{
		{Path: thirdSourcePath},
		{Path: packTitle + "/The.Quill.Docks.S02E01E02.1080p.mkv"},
		{Path: packTitle + "/Sample/S02E01.mkv"},
		{Path: packTitle + "/S02E01.sample.mp4"},
		{Path: packTitle + "/Subs/S02E02.en.srt"},
		{Path: packTitle + "/notes.nfo"},
		{Path: packTitle + "/random.mkv", Sample: true},
		{Path: packTitle, Mode: fs.ModeDir},
	}
}

func TestBuildSeasonPack(t *testing.T) {
	auth, current, payload := seasonFixture()
	auth.Gain = []int64{809, 301}
	current.Incumbents = []Incumbent{
		{Path: "Quill Harbor (2024)/Season 2/old-z.mkv", ItemIDs: []int64{809, 301}},
		{Path: "Quill Harbor (2024)/Season 2/old-a.mp4", ItemIDs: []int64{301}},
		{Path: "Quill Harbor (2024)/Season 2/untouched.mkv", ItemIDs: []int64{207}},
	}
	want := Plan{RootID: "tv-hd", TitleSlotID: 61, Placements: []Placement{{
		Source:      payload[1].Path,
		Destination: "Quill Harbor (2024)/Season 2/Quill Harbor - S02E01-E02 - Low Tide.mkv",
		Episodes:    []EpisodeRef{first, second},
		Retire:      []string{current.Incumbents[1].Path, current.Incumbents[0].Path},
	}}}
	got, err := Build(arr.Engine{}, auth, current, payload)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Build = %#v, %v; want %#v", got, err, want)
	}
	reordered := slices.Clone(payload)
	slices.Reverse(reordered)
	reorderedAuth, reorderedCurrent := auth, current
	reorderedAuth.Covered = []EpisodeRef{third, second, first}
	reorderedAuth.Gain = []int64{301, 809}
	reorderedCurrent.Episodes = slices.Clone(current.Episodes)
	reorderedCurrent.Incumbents = slices.Clone(current.Incumbents)
	slices.Reverse(reorderedCurrent.Episodes)
	slices.Reverse(reorderedCurrent.Incumbents)
	if again, err := Build(arr.Engine{}, reorderedAuth, reorderedCurrent, reordered); err != nil || !reflect.DeepEqual(got, again) {
		t.Fatalf("input reordering changed plan: %#v, %v", again, err)
	}
	if auth.Gain[0] != 809 || current.Episodes[0].EpisodeRef != third || payload[0].Path != thirdSourcePath {
		t.Fatal("planner mutated input")
	}
}

func TestBuildMultiEpisodeRelease(t *testing.T) {
	auth, current, _ := seasonFixture()
	auth.ReleaseTitle = "The.Quill.Docks.S02E01-02.1080p"
	auth.Covered = []EpisodeRef{second, first}
	auth.Gain = []int64{809, 301}
	current.SeasonFolder = false
	payload := []Entry{
		{Path: auth.ReleaseTitle + "/S02E02.mkv"},
		{Path: auth.ReleaseTitle + "/Quill.Harbor.S02E01.MP4"},
	}
	want := Plan{RootID: "tv-hd", TitleSlotID: 61, Placements: []Placement{
		{Source: payload[1].Path, Destination: seriesPath + "/Quill Harbor - S02E01 - Low Tide Part 1.mp4", Episodes: []EpisodeRef{first}},
		{Source: payload[0].Path, Destination: seriesPath + "/Quill Harbor - S02E02 - Low Tide Part 2.mkv", Episodes: []EpisodeRef{second}},
	}}
	got, err := Build(arr.Engine{}, auth, current, payload)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Build = %#v, %v; want %#v", got, err, want)
	}

	payload = []Entry{{Path: "Quill.Harbor.S02E01-E02.1080p.mkv"}}
	got, err = Build(arr.Engine{}, auth, current, payload)
	if err != nil || len(got.Placements) != 1 || !slices.Equal(got.Placements[0].Episodes, []EpisodeRef{first, second}) {
		t.Fatalf("joined video = %#v, %v", got, err)
	}
}

// The series type picks the file template and a stored scheme replaces the
// built-in one (IMP-097, DOM-044).
func TestBuildNamesBySeriesTypeAndScheme(t *testing.T) {
	absolute := func(n int) *int { return &n }
	dated := func(current *Snapshot) {
		dates := map[int]string{1: "2024-05-01", 2: "2024-05-02", 3: "2024-05-03"}
		for i := range current.Episodes {
			current.Episodes[i].AirDate = dates[current.Episodes[i].Number]
			current.Episodes[i].Absolute = absolute(10 + current.Episodes[i].Number)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*Snapshot)
		want   string
	}{
		{"daily", func(s *Snapshot) { s.Series.Type = naming.SeriesDaily }, "Quill Harbor (2024)/Season 2/Quill Harbor - 2024-05-03 - Beacon.mp4"},
		{"anime", func(s *Snapshot) {
			s.Series.Type = naming.SeriesAnime
			s.Templates = naming.TVTemplates{FileAnime: "{Series Title} - {absolute:000} - {Episode Title}"}
		}, "Quill Harbor (2024)/Season 2/Quill Harbor - 013 - Beacon.mp4"},
		{"anime without absolute template", func(s *Snapshot) { s.Series.Type = naming.SeriesAnime }, "Quill Harbor (2024)/Season 2/Quill Harbor - S02E03 - Beacon.mp4"},
		{"stored standard scheme", func(s *Snapshot) {
			s.Templates = naming.TVTemplates{FileStandard: "{Series.Title}.{season:0}x{episode:00}", SeasonFolder: "S{season:00}"}
			s.Options = naming.Options{Colon: naming.ColonDash}
		}, "Quill Harbor (2024)/S02/Quill.Harbor.2x03.mp4"},
		{"rename off", func(s *Snapshot) { s.KeepFilename = true }, "Quill Harbor (2024)/Season 2/S02E03.MP4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth, current, payload := seasonFixture()
			auth.Gain = []int64{207}
			dated(&current)
			tc.change(&current)
			got, err := Build(arr.Engine{}, auth, current, payload)
			if err != nil {
				t.Fatal(err)
			}
			var destination string
			for _, placement := range got.Placements {
				if placement.Source == thirdSourcePath {
					destination = placement.Destination
				}
			}
			if destination != tc.want {
				t.Fatalf("destination = %q, want %q (plan %#v)", destination, tc.want, got)
			}
		})
	}

	auth, current, payload := seasonFixture()
	current.Series.Type = naming.SeriesDaily
	assertRejected(t, auth, current, payload, ErrDestination)
}

func TestBuildRejectsStaleOrInvalidAuthorization(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Authorization, *Snapshot)
	}{
		{"wrong slot", func(a *Authorization, s *Snapshot) { s.TitleSlotID++ }},
		{"wrong season ID", func(a *Authorization, s *Snapshot) { s.SeasonID++ }},
		{"renumbered IDs", func(a *Authorization, s *Snapshot) {
			s.Episodes[0].Number, s.Episodes[1].Number = s.Episodes[1].Number, s.Episodes[0].Number
		}},
		{"duplicate catalog number", func(a *Authorization, s *Snapshot) { s.Episodes[0].Number = s.Episodes[1].Number }},
		{"duplicate catalog ID", func(a *Authorization, s *Snapshot) { s.Episodes[0].ItemID = s.Episodes[1].ItemID }},
		{"new catalog episode", func(a *Authorization, s *Snapshot) {
			s.Episodes = append(s.Episodes, Episode{EpisodeRef: EpisodeRef{88, 4}})
		}},
		{"duplicate coverage", func(a *Authorization, s *Snapshot) { a.Covered[1] = a.Covered[0] }},
		{"duplicate gain", func(a *Authorization, s *Snapshot) { a.Gain[1] = a.Gain[0] }},
		{"empty gain", func(a *Authorization, s *Snapshot) { a.Gain = nil }},
		{"foreign gain", func(a *Authorization, s *Snapshot) { a.Gain[0] = 777 }},
		{"wrong series", func(a *Authorization, s *Snapshot) { a.ReleaseTitle = "Other.Show.S02" }},
		{"wrong season", func(a *Authorization, s *Snapshot) { a.ReleaseTitle = "Quill.Harbor.S01" }},
		{"unknown series type", func(a *Authorization, s *Snapshot) { s.Series.Type = "documentary" }},
		{"partial pack", func(a *Authorization, s *Snapshot) { a.ReleaseTitle = "Quill.Harbor.S02.Part.2" }},
		{"multi-season", func(a *Authorization, s *Snapshot) { a.ReleaseTitle = "Quill.Harbor.S01.S02" }},
		{"partial multi-episode gain", func(a *Authorization, s *Snapshot) { a.ReleaseTitle = "Quill.Harbor.S02E01E02E03"; a.Gain = a.Gain[:2] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth, current, payload := seasonFixture()
			tc.change(&auth, &current)
			assertRejected(t, auth, current, payload, ErrAuthorization)
		})
	}
}

func TestBuildRejectsPayloadLayout(t *testing.T) {
	for _, tc := range []struct {
		name    string
		path    string
		mode    fs.FileMode
		replace bool
		want    error
	}{
		{name: "wrong series", path: "Other.Show.S02E03.mp4", replace: true, want: ErrGrabMismatch},
		{name: "out of season", path: "Quill.Harbor.S03E03.mp4", replace: true, want: ErrGrabMismatch},
		{name: "out of coverage", path: "Quill.Harbor.S02E04.mp4", replace: true, want: ErrGrabMismatch},
		{name: "obfuscated", path: "3fc2a15b.mp4", replace: true, want: ErrGrabMismatch},
		{name: "whole season video", path: packTitle + ".mp4", replace: true, want: ErrGrabMismatch},
		{name: "daily date", path: "Quill.Harbor.S02E03.2024.04.01.mp4", replace: true, want: ErrGrabMismatch},
		{name: "split episode", path: "Quill.Harbor.S02E03.Part.1.mp4", replace: true, want: ErrGrabMismatch},
		{name: "second claim", path: "Quill.Harbor.S02E03.S02E04.mp4", replace: true, want: ErrGrabMismatch},
		{name: "ambiguous range suffix", path: "Quill.Harbor.S02E03.thru.04.mp4", replace: true, want: ErrGrabMismatch},
		{name: "gap in joined video", path: "Quill.Harbor.S02E01E03.mp4", replace: true, want: ErrGrabMismatch},
		{name: "conflicting folder season", path: "Season 03/S02E03.mp4", replace: true, want: ErrFolderMismatch},
		{name: "conflicting folder episode", path: "Quill.Harbor.S02E01/S02E03.mp4", replace: true, want: ErrFolderMismatch},
		{name: "conflicting folder series", path: "Other.Show.S02/S02E03.mp4", replace: true, want: ErrFolderMismatch},
		{name: "absent covered video", path: "notes.txt", replace: true, want: ErrMissingEpisode},
		{name: "duplicate episode", path: "S02E02.mp4", want: ErrDuplicateEpisode},
		{name: "traversal", path: "../S02E03.mp4", want: ErrUnsafePayload},
		{name: "absolute", path: "/S02E03.mp4", want: ErrUnsafePayload},
		{name: "Windows separator", path: `folder\S02E03.mp4`, want: ErrUnsafePayload},
		{name: "drive path", path: "C:/S02E03.mp4", want: ErrUnsafePayload},
		{name: "up-level component", path: "a/../S02E03.mp4", want: ErrUnsafePayload},
		{name: "control character", path: "sample\x00.mp4", want: ErrUnsafePayload},
		{name: "duplicate path", path: thirdSourcePath, want: ErrUnsafePayload},
		{name: "case alias", path: packTitle + "/season 02/other.txt", want: ErrUnsafePayload},
		{name: "file shadows directory", path: packTitle + "/Season 02", want: ErrUnsafePayload},
		{name: "symlink sample", path: "Sample/video.mkv", mode: fs.ModeSymlink, want: ErrUnsafePayload},
		{name: "special file", path: "other.txt", mode: fs.ModeNamedPipe, want: ErrUnsafePayload},
		{name: "unsupported executable", path: "setup.exe", want: ErrUnsafePayload},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth, current, payload := seasonFixture()
			entry := Entry{Path: tc.path, Mode: tc.mode}
			if tc.replace {
				payload[0] = entry
			} else {
				payload = append(payload, entry)
			}
			assertRejected(t, auth, current, payload, tc.want)
		})
	}
}

func TestBuildDestinationUnicodeAlias(t *testing.T) {
	auth, current, payload := seasonFixture()
	current.SeriesPath = "Café"
	current.Occupied = []Entry{{Path: "Cafe\u0301/older.mkv"}}
	assertRejected(t, auth, current, payload, ErrDestination)
}

func TestBuildProtectsNonGainEpisodes(t *testing.T) {
	auth, current, payload := seasonFixture()
	auth.Gain = []int64{301, 207}
	assertRejected(t, auth, current, payload, ErrMixedGain)

	auth.Gain = []int64{207}
	payload = payload[1:]
	assertRejected(t, auth, current, payload, ErrMissingEpisode)

	_, _, payload = seasonFixture()
	current.Incumbents = []Incumbent{{Path: seriesPath + "/existing.mkv", ItemIDs: []int64{207, 809}}}
	assertRejected(t, auth, current, payload, ErrExistingCoverage)
	current.Incumbents[0].ItemIDs = []int64{207, 991}
	assertRejected(t, auth, current, payload, ErrExistingCoverage)

	// Even an authorized episode in another incoming file cannot be retired
	// by the placement for this video alone.
	auth.Gain = []int64{301, 809, 207}
	current.Incumbents[0].ItemIDs = []int64{207, 809}
	assertRejected(t, auth, current, payload, ErrExistingCoverage)
}

func TestBuildDestinationConflicts(t *testing.T) {
	auth, current, payload := seasonFixture()
	baseline, err := Build(arr.Engine{}, auth, current, payload)
	if err != nil {
		t.Fatal(err)
	}
	name := baseline.Placements[0].Destination
	for _, tc := range []struct {
		name  string
		entry Entry
	}{
		{"occupied", Entry{Path: name}},
		{"directory at file path", Entry{Path: name, Mode: fs.ModeDir}},
		{"case-folded leaf", Entry{Path: seriesPath + "/Season 2/quill harbor - S02E01-E02 - Low Tide.mkv"}},
		{"case-folded ancestor", Entry{Path: seriesPath + "/season 2/other.mkv"}},
		{"symlink ancestor", Entry{Path: seriesPath + "/Season 2", Mode: fs.ModeSymlink}},
		{"symlink leaf", Entry{Path: name, Mode: fs.ModeSymlink}},
		{"file ancestor", Entry{Path: seriesPath + "/Season 2"}},
		{"implicit directory at file path", Entry{Path: name + "/descendant"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current.Occupied = []Entry{tc.entry}
			assertRejected(t, auth, current, payload, ErrDestination)
		})
	}
	current.Occupied = []Entry{{Path: seriesPath + "/Season 2", Mode: fs.ModeDir}}
	current.Incumbents = []Incumbent{{Path: name, ItemIDs: []int64{301, 809}}}
	got, err := Build(arr.Engine{}, auth, current, payload)
	if err != nil || !slices.Equal(got.Placements[0].Retire, []string{name}) {
		t.Fatalf("authorized replacement = %#v, %v", got, err)
	}
}

func assertRejected(t *testing.T, auth Authorization, current Snapshot, payload []Entry, want error) {
	t.Helper()
	got, err := Build(arr.Engine{}, auth, current, payload)
	if !errors.Is(err, want) || !reflect.DeepEqual(got, Plan{}) {
		t.Fatalf("Build = %#v, %v; want empty plan and %v", got, err, want)
	}
}
