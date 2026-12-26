package fileclass

import "testing"

func TestOf(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind Kind
		want Class
	}{
		{"Show/Show.S01E01.mkv", TV, Media},
		{"Movie.2024.MP4", Movie, Media},
		{"Album/01.flac", Music, Media},
		{"Album/01.flac", Movie, Other},
		{"Show/Show.S01E01.srt", TV, Extra},
		{"Show/Sample/show.mkv", TV, Sample},
		{"Show/show-sample.mkv", TV, Sample},
		{"Show/show.sample.mkv", TV, Sample},
		{"Show/Samples.Of.Life.mkv", Movie, Media},
		{"Show/show.rar", TV, Archive},
		{"Show/show.r00", TV, Archive},
		{"Show/show.7z.001", TV, Archive},
		{"Comic/issue.cbz", Comic, Media},
		{"Comic/issue.cbz", Movie, Archive},
		{"Show/Show.S01E01.mkv.exe", TV, Executable},
		{"Show/sample/setup.exe", TV, Executable},
		{"Show/Free Movies.lnk", TV, Dangerous},
		{"Show/README", TV, Other},
	} {
		if got := Of(tc.name, tc.kind); got != tc.want {
			t.Errorf("Of(%q, %s) = %s, want %s", tc.name, tc.kind, got, tc.want)
		}
	}
}
