package libraryscan

import (
	"context"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestParseTitle(t *testing.T) {
	for name, want := range map[string]struct {
		title string
		year  int
	}{
		"Blade Runner (1982) [Final Cut].mkv":  {"Blade Runner", 1982},
		"Lantern.Harbor.2024.1080p.WEB-DL.mp4": {"Lantern Harbor", 2024},
		"Lantern Harbor (2024)":                {"Lantern Harbor", 2024},
		"2001 A Space Odyssey (1968).mkv":      {"2001 A Space Odyssey", 1968},
		"No Year Here.mkv":                     {"No Year Here", 0},
	} {
		title, year := ParseTitle(name)
		if title != want.title || year != want.year {
			t.Errorf("ParseTitle(%q) = %q, %d; want %q, %d", name, title, year, want.title, want.year)
		}
	}
	if !SameTitle("Lantern Harbor", "lantern.harbor") || SameTitle("", "") || SameTitle("A", "B") {
		t.Fatal("SameTitle normalisation")
	}
}

func TestClassifyAndSubtitleTags(t *testing.T) {
	cases := map[string]Class{
		"Movie (2020).mkv": ClassVideo, "Movie (2020)-sample.mkv": ClassOther, "Movie (2020).trailer.mp4": ClassOther,
		"Movie (2020).en.srt": ClassSubtitle, "movie.nfo": ClassNFO, "poster.jpg": ClassImage, ".hidden.mkv": ClassOther,
		"notes.txt": ClassOther,
	}
	for name, want := range cases {
		if got := Classify(name); got != want {
			t.Errorf("Classify(%q) = %s, want %s", name, got, want)
		}
	}
	lang, forced, hi := subtitleTags("Movie (2020)", "Movie (2020).pt-BR.sdh.forced.srt")
	if lang != "pt-BR" || !forced || !hi {
		t.Fatalf("tags = %s %v %v", lang, forced, hi)
	}
	if lang, _, _ := subtitleTags("Movie (2020)", "Movie (2020).srt"); lang != "und" {
		t.Fatalf("bare subtitle language = %s", lang)
	}
}

// tree writes files (relative path → content) under a new temp root.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func walk(t *testing.T, dir string, opts WalkOptions) Listing {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	listing, err := Walk(context.Background(), root, opts)
	if err != nil {
		t.Fatal(err)
	}
	return listing
}

func paths(entries []Entry) []string {
	var out []string
	for _, entry := range entries {
		out = append(out, entry.Path)
	}
	slices.Sort(out)
	return out
}

func TestWalkSkipsIgnoredAndWorkingFolders(t *testing.T) {
	dir := tree(t, map[string]string{
		"A (2020)/A (2020).mkv":         "a",
		"A (2020)/A (2020).part":        "x",
		"A (2020)/.bonnyreadignore":     "*.part\nprivate/\n",
		"A (2020)/private/keep.mkv":     "p",
		"_UNPACK_B/B.mkv":               "b",
		".Trash/C.mkv":                  "c",
		"@eaDir/thumb.jpg":              "t",
		"D (2021)/D (2021).mkv":         "d",
		"D (2021)/skip/never.mkv":       "n",
		".bonnyread-root":               "marker",
		"E (2022)/E (2022).mkv":         "e",
		"E (2022)/extras/E-trailer.mkv": "t",
	})
	listing := walk(t, dir, WalkOptions{Ignore: []string{"D (2021)/skip/"}})
	want := []string{"A (2020)/A (2020).mkv", "D (2021)/D (2021).mkv", "E (2022)/E (2022).mkv", "E (2022)/extras/E-trailer.mkv"}
	if got := paths(listing.Entries); !slices.Equal(got, want) {
		t.Fatalf("entries = %q, want %q", got, want)
	}
	for _, entry := range listing.Entries {
		if entry.Key == "" || entry.MtimeNs == 0 {
			t.Fatalf("entry %q lacks key or mtime", entry.Path)
		}
	}
	scoped := walk(t, dir, WalkOptions{Scope: "A (2020)"})
	if got := paths(scoped.Entries); !slices.Equal(got, []string{"A (2020)/A (2020).mkv"}) {
		t.Fatalf("scoped entries = %q", got)
	}
	if missing := walk(t, dir, WalkOptions{Scope: "Gone"}); !missing.ScopeMissing {
		t.Fatal("missing scope not reported")
	}
}

// scanState carries catalog rows between reconciliations as the app would.
type scanState struct {
	known  []Known
	extras []KnownExtra
	movies []Movie
	nextID int
}

func (state *scanState) apply(t *testing.T, result Result, nowMs int64) {
	t.Helper()
	index := func(id int) int {
		return slices.IndexFunc(state.known, func(k Known) bool { return k.ID == id })
	}
	for _, update := range append(slices.Clone(result.Updates), result.Reappeared...) {
		row := &state.known[index(update.ID)]
		row.Size, row.MtimeNs, row.Key, row.Missing, row.MissingSinceMs = update.Size, update.MtimeNs, update.Key, false, 0
	}
	for _, move := range result.Moves {
		row := &state.known[index(move.ID)]
		row.Path, row.Size, row.MtimeNs, row.Key, row.Missing = move.To, move.Size, move.MtimeNs, move.Key, false
	}
	for _, missing := range result.Missing {
		row := &state.known[index(missing.ID)]
		row.Missing, row.MissingSinceMs = true, nowMs
	}
	for _, expired := range result.Expired {
		state.known = slices.Delete(state.known, index(expired.ID), index(expired.ID)+1)
		state.extras = slices.DeleteFunc(state.extras, func(e KnownExtra) bool { return e.MediaFileID == expired.ID })
	}
	for _, link := range result.Links {
		state.nextID++
		state.known = append(state.known, Known{ID: state.nextID, ItemID: link.ItemID, Path: link.Path, Size: link.Size, MtimeNs: link.MtimeNs, Key: link.Key})
	}
	for _, removed := range result.ExtrasRemove {
		state.extras = slices.DeleteFunc(state.extras, func(e KnownExtra) bool { return e.ID == removed.ID })
	}
	for _, add := range result.ExtrasAdd {
		owner := slices.IndexFunc(state.known, func(k Known) bool { return k.Path == add.OwnerPath })
		state.nextID++
		state.extras = append(state.extras, KnownExtra{ID: state.nextID, MediaFileID: state.known[owner].ID, Path: add.Path})
	}
}

func (state *scanState) reconcile(t *testing.T, dir string, mode Mode, scope string, nowMs int64) Result {
	t.Helper()
	listing := walk(t, dir, WalkOptions{Scope: scope})
	if mode == ModeLight {
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		listing = Listing{}
		for _, known := range state.known {
			if entry, ok, err := Stat(root, known.Path); err != nil {
				t.Fatal(err)
			} else if ok {
				listing.Entries = append(listing.Entries, entry)
			}
		}
		root.Close()
	}
	result := Reconcile(arr.Engine{}, Input{Mode: mode, Scope: scope, Known: slices.Clone(state.known), Extras: state.extras,
		Movies: state.movies, Listing: listing, NowMs: nowMs})
	state.apply(t, result, nowMs)
	return result
}

// seed records every video in dir for movie id 1 the way an import would.
func seed(t *testing.T, dir string, movies ...Movie) *scanState {
	t.Helper()
	state := &scanState{movies: movies}
	for _, entry := range walk(t, dir, WalkOptions{}).Entries {
		if entry.Class != ClassVideo {
			continue
		}
		title, year := ParseTitle(filepath.Base(entry.Path))
		movie := slices.IndexFunc(movies, func(m Movie) bool { return m.Year == year && SameTitle(m.Title, title) })
		if movie < 0 {
			continue
		}
		state.nextID++
		state.known = append(state.known, Known{ID: state.nextID, ItemID: movies[movie].ID, Path: entry.Path, Size: entry.Size})
	}
	return state
}

func TestReconcileNewChangedMovedMissing(t *testing.T) {
	dir := tree(t, map[string]string{
		"Alpha (2001)/Alpha (2001).mkv": "alpha",
		"Beta (2002)/Beta (2002).mkv":   "beta",
	})
	state := seed(t, dir, Movie{ID: 1, Title: "Alpha", Year: 2001}, Movie{ID: 2, Title: "Beta", Year: 2002})
	now := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC).UnixMilli()

	// The first scan records mtimes and keys quietly.
	first := state.reconcile(t, dir, ModeFull, "", now)
	if first.Counts.Changed != 0 || len(first.Updates) != 2 || !first.Updates[0].Quiet {
		t.Fatalf("first scan = %+v", first)
	}

	// New file in a new folder, a changed file, and a rename.
	if err := os.WriteFile(filepath.Join(dir, "Alpha (2001)/Alpha (2001).mkv"), []byte("alpha, longer"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "Beta (2002)/Beta (2002).mkv"), filepath.Join(dir, "Beta (2002)/Beta (2002) [1080p].mkv")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "Gamma (2003)"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Gamma (2003)/Gamma (2003).mkv"), []byte("gamma"), 0o644); err != nil {
		t.Fatal(err)
	}
	second := state.reconcile(t, dir, ModeFull, "", now)
	if second.Counts.Changed != 1 || second.Counts.Moved != 1 || second.Counts.Missing != 0 || second.Counts.Unmapped != 1 {
		t.Fatalf("second scan counts = %+v", second.Counts)
	}
	if second.Moves[0].From != "Beta (2002)/Beta (2002).mkv" || second.Moves[0].To != "Beta (2002)/Beta (2002) [1080p].mkv" {
		t.Fatalf("move = %+v", second.Moves[0])
	}
	if second.Unmapped[0].Reason != UnmappedNewFolder || second.Unmapped[0].Folder != "Gamma (2003)" {
		t.Fatalf("unmapped = %+v", second.Unmapped)
	}

	// A deleted file goes missing, stays for the grace period, then expires.
	if err := os.Remove(filepath.Join(dir, "Alpha (2001)/Alpha (2001).mkv")); err != nil {
		t.Fatal(err)
	}
	third := state.reconcile(t, dir, ModeFull, "", now)
	if len(third.Missing) != 1 || third.Missing[0].ItemID != 1 || len(third.Expired) != 0 {
		t.Fatalf("third scan = %+v", third)
	}
	again := state.reconcile(t, dir, ModeLight, "", now+int64(6*24*time.Hour/time.Millisecond))
	if len(again.Missing) != 0 || len(again.Expired) != 0 {
		t.Fatalf("within grace = %+v", again)
	}
	expired := state.reconcile(t, dir, ModeLight, "", now+DefaultGrace.Milliseconds())
	if len(expired.Expired) != 1 || expired.Expired[0].ItemID != 1 {
		t.Fatalf("after grace = %+v", expired)
	}
}

func TestReconcileReappearAndAutoLink(t *testing.T) {
	dir := tree(t, map[string]string{"Alpha (2001)/Alpha (2001).mkv": "alpha"})
	state := seed(t, dir, Movie{ID: 1, Title: "Alpha", Year: 2001})
	now := int64(1_000_000)
	state.reconcile(t, dir, ModeFull, "", now)
	video := filepath.Join(dir, "Alpha (2001)/Alpha (2001).mkv")
	hidden := filepath.Join(t.TempDir(), "hold.mkv")
	// Hold the file outside the root so the root is not empty while it is gone.
	if err := os.WriteFile(filepath.Join(dir, "Alpha (2001)/Alpha (2001).nfo"), []byte("<movie/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Other.mkv"), []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(video, hidden); err != nil {
		t.Fatal(err)
	}
	if result := state.reconcile(t, dir, ModeFull, "", now); len(result.Missing) != 1 {
		t.Fatalf("missing = %+v", result)
	}
	// Reappearing within the grace period returns the row to present.
	if err := os.Rename(hidden, video); err != nil {
		t.Fatal(err)
	}
	if result := state.reconcile(t, dir, ModeFull, "", now+1); len(result.Reappeared) != 1 {
		t.Fatalf("reappeared = %+v", result)
	}
	// A replacement copy with a new name in the item folder is linked to the
	// movie once its old file is missing, and is unmapped while it is not.
	copyPath := filepath.Join(dir, "Alpha (2001)/Alpha (2001) [Remux].mkv")
	if err := os.WriteFile(copyPath, []byte("alpha remux"), 0o644); err != nil {
		t.Fatal(err)
	}
	result := state.reconcile(t, dir, ModeFull, "", now+2)
	if len(result.Links) != 0 || len(result.Unmapped) != 2 || result.Unmapped[0].Reason != UnmappedItemFolder || result.Unmapped[0].ItemID != 1 {
		t.Fatalf("upgrade conflict = %+v", result.Unmapped)
	}
	if err := os.Remove(video); err != nil {
		t.Fatal(err)
	}
	result = state.reconcile(t, dir, ModeFull, "", now+3)
	if len(result.Missing) != 1 || len(result.Links) != 1 || result.Links[0].ItemID != 1 || result.Links[0].Path != "Alpha (2001)/Alpha (2001) [Remux].mkv" {
		t.Fatalf("auto link = %+v", result)
	}
	// The NFO follows the linked file.
	if len(result.ExtrasAdd) != 1 || result.ExtrasAdd[0].OwnerPath != result.Links[0].Path || result.ExtrasAdd[0].Kind != ExtraNFO || result.ExtrasAdd[0].Managed {
		t.Fatalf("extras = %+v", result.ExtrasAdd)
	}
}

func TestReconcileRootEmptyGuard(t *testing.T) {
	dir := tree(t, map[string]string{"Alpha (2001)/Alpha (2001).mkv": "alpha", "Beta (2002)/Beta (2002).mkv": "beta"})
	state := seed(t, dir, Movie{ID: 1, Title: "Alpha", Year: 2001}, Movie{ID: 2, Title: "Beta", Year: 2002})
	state.reconcile(t, dir, ModeFull, "", 1)
	for _, name := range []string{"Alpha (2001)", "Beta (2002)"} {
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	// The files are marked missing, but nothing expires while the root
	// shows none of its files.
	first := state.reconcile(t, dir, ModeFull, "", 2)
	if !first.RootEmpty || len(first.Missing) != 2 {
		t.Fatalf("empty root = %+v", first)
	}
	for _, mode := range []Mode{ModeFull, ModeLight} {
		result := state.reconcile(t, dir, mode, "", DefaultGrace.Milliseconds()*2)
		if !result.RootEmpty || len(result.Missing) != 0 || len(result.Expired) != 0 {
			t.Fatalf("%s: empty root after grace = %+v", mode, result)
		}
	}
	// Once another file is present, the grace period applies again.
	writeFile(t, filepath.Join(dir, "Gamma (2003)/Gamma (2003).mkv"), "gamma")
	result := state.reconcile(t, dir, ModeFull, "", DefaultGrace.Milliseconds()*2)
	if result.RootEmpty || len(result.Expired) != 2 {
		t.Fatalf("after the root has files again = %+v", result)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileExtras(t *testing.T) {
	dir := tree(t, map[string]string{
		"Alpha (2001)/Alpha (2001).mkv":                "alpha",
		"Alpha (2001)/Alpha (2001).en.srt":             "1",
		"Alpha (2001)/Subs/Alpha (2001).fr.forced.srt": "2",
		"Alpha (2001)/movie.nfo":                       "<movie/>",
		"Alpha (2001)/poster.jpg":                      "img",
		"Duo/Beta (2002).mkv":                          "beta",
		"Duo/Gamma (2003).mkv":                         "gamma",
		"Duo/Beta (2002).de.hi.srt":                    "3",
		"Duo/Gamma (2003)-poster.jpg":                  "img",
		"Duo/folder.jpg":                               "unassociated",
	})
	state := seed(t, dir, Movie{ID: 1, Title: "Alpha", Year: 2001}, Movie{ID: 2, Title: "Beta", Year: 2002}, Movie{ID: 3, Title: "Gamma", Year: 2003})
	result := state.reconcile(t, dir, ModeFull, "", 1)
	got := map[string]ExtraAdd{}
	for _, extra := range result.ExtrasAdd {
		got[extra.Path] = extra
	}
	if len(got) != 6 {
		t.Fatalf("extras = %+v", result.ExtrasAdd)
	}
	if sub := got["Alpha (2001)/Subs/Alpha (2001).fr.forced.srt"]; sub.OwnerPath != "Alpha (2001)/Alpha (2001).mkv" || sub.Language != "fr" || !sub.Forced || !sub.Managed {
		t.Fatalf("subs folder subtitle = %+v", sub)
	}
	if sub := got["Duo/Beta (2002).de.hi.srt"]; sub.OwnerPath != "Duo/Beta (2002).mkv" || sub.Language != "de" || !sub.HearingImpaired {
		t.Fatalf("shared folder subtitle = %+v", sub)
	}
	if image := got["Duo/Gamma (2003)-poster.jpg"]; image.OwnerPath != "Duo/Gamma (2003).mkv" || image.Managed {
		t.Fatalf("poster = %+v", image)
	}
	if _, ok := got["Duo/folder.jpg"]; ok {
		t.Fatal("unassociated image linked")
	}
	// A second scan is a no-op; a deleted sidecar is forgotten.
	if again := state.reconcile(t, dir, ModeFull, "", 2); len(again.ExtrasAdd)+len(again.ExtrasRemove) != 0 {
		t.Fatalf("rescan extras = %+v", again)
	}
	if err := os.Remove(filepath.Join(dir, "Alpha (2001)/poster.jpg")); err != nil {
		t.Fatal(err)
	}
	removed := state.reconcile(t, dir, ModeFull, "", 3)
	if len(removed.ExtrasRemove) != 1 || removed.ExtrasRemove[0].Path != "Alpha (2001)/poster.jpg" {
		t.Fatalf("removed extras = %+v", removed)
	}
	// Moving the folder keeps the extras with the moved file.
	if err := os.Rename(filepath.Join(dir, "Alpha (2001)"), filepath.Join(dir, "Alpha (2001) [Final]")); err != nil {
		t.Fatal(err)
	}
	moved := state.reconcile(t, dir, ModeFull, "", 4)
	if len(moved.Moves) != 1 || len(moved.ExtrasAdd) != 3 || len(moved.ExtrasRemove) != 3 {
		t.Fatalf("moved folder = moves %d, add %d, remove %d", len(moved.Moves), len(moved.ExtrasAdd), len(moved.ExtrasRemove))
	}
}

// TestReconcileInodeReuseIsNotAMove feeds synthetic listings so the inode
// collision does not depend on the filesystem: a new file that reuses a
// deleted file's dev:inode key and size, but not its mtime, is new.
func TestReconcileInodeReuseIsNotAMove(t *testing.T) {
	const key = "1:2a"
	movies := []Movie{{ID: 1, Title: "Alpha", Year: 2001}, {ID: 2, Title: "Gamma", Year: 2003}}
	known := []Known{{ID: 7, ItemID: 1, Path: "Alpha (2001)/Alpha (2001).mkv", Size: 5, MtimeNs: 1_000, Key: key}}
	gamma := Entry{Path: "Gamma (2003)/Gamma (2003).mkv", Size: 5, MtimeNs: 2_000, Key: key, Class: ClassVideo}

	result := Reconcile(arr.Engine{}, Input{Mode: ModeFull, Known: known, Movies: movies,
		Listing: Listing{Entries: []Entry{gamma}}, NowMs: 10, Grace: DefaultGrace})
	if len(result.Moves) != 0 || len(result.Missing) != 1 || result.Missing[0].ID != 7 || len(result.Unmapped) != 1 || result.Unmapped[0].Path != gamma.Path {
		t.Fatalf("inode reuse = %+v", result)
	}

	// The same key, size and mtime is a rename.
	gamma.MtimeNs = 1_000
	result = Reconcile(arr.Engine{}, Input{Mode: ModeFull, Known: known, Movies: movies,
		Listing: Listing{Entries: []Entry{gamma}}, NowMs: 10, Grace: DefaultGrace})
	if len(result.Moves) != 1 || result.Moves[0].ID != 7 || result.Moves[0].To != gamma.Path || len(result.Missing) != 0 {
		t.Fatalf("rename = %+v", result)
	}

	// A row without a recorded mtime is never matched by key alone.
	known[0].MtimeNs = 0
	result = Reconcile(arr.Engine{}, Input{Mode: ModeFull, Known: known, Movies: movies,
		Listing: Listing{Entries: []Entry{gamma}}, NowMs: 10, Grace: DefaultGrace})
	if len(result.Moves) != 0 || len(result.Missing) != 1 {
		t.Fatalf("unrecorded mtime = %+v", result)
	}
}
