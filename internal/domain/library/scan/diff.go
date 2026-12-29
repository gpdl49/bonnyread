package libraryscan

import (
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"path"
	"slices"
	"strings"
	"time"
)

// DefaultGrace is how long a missing file's row is kept (IMP-079, DOM-064).
const DefaultGrace = 7 * 24 * time.Hour

// Known is a catalogued MediaFile of the scanned root.
type Known struct {
	ID     int
	ItemID int64
	Path   string
	Size   int64
	// MtimeNs is 0 until a scan has recorded it.
	MtimeNs        int64
	Key            string
	Missing        bool
	MissingSinceMs int64
	// EpisodeIDs are the episode items a TV file is linked to. ItemID is
	// then the file's TitleSlot.
	EpisodeIDs []int64
}

// KnownExtra is a catalogued ExtraFile of a Known file.
type KnownExtra struct {
	ID          int
	MediaFileID int
	Path        string
}

// Movie is a catalog movie with a file in the scanned root.
type Movie struct {
	ID    int64
	Title string
	Year  int
}

// Mode selects what a scan compares (IMP-081, IMP-082).
type Mode string

const (
	// ModeFull walks the whole root.
	ModeFull Mode = "full"
	// ModeLight only stats the catalogued paths: changed and missing files,
	// no discovery and no extras.
	ModeLight Mode = "light"
	// ModeTargeted walks one container folder (watcher events).
	ModeTargeted Mode = "targeted"
)

// Input is everything a reconciliation reads.
type Input struct {
	Mode   Mode
	Scope  string // ModeTargeted only
	Known  []Known
	Extras []KnownExtra
	// ReservedVideoPaths belong to canonical files outside the legacy catalog.
	ReservedVideoPaths map[string]bool
	Movies             []Movie
	// TV selects TV matching: new videos are matched to the episodes of
	// the Series whose folder holds them (IMP-079 item 3) instead of to
	// Movies.
	TV      bool
	Series  []Series
	Listing Listing
	NowMs   int64
	Grace   time.Duration
}

// Update records a present file's current size, mtime and key. Quiet
// updates only fill in values a scan had not recorded yet.
type Update struct {
	ID      int
	Path    string
	Size    int64
	MtimeNs int64
	Key     string
	Quiet   bool
}

type Move struct {
	ID      int
	ItemID  int64
	From    string
	To      string
	Size    int64
	MtimeNs int64
	Key     string
}

// Link is a new file auto-accepted for a movie or for TV episodes
// (IMP-079 item 3). For TV, ItemID is the series' TitleSlot.
type Link struct {
	ItemID   int64
	Path     string
	Size     int64
	MtimeNs  int64
	Key      string
	Episodes []TVLinkEpisode
}

type UnmappedReason string

const (
	UnmappedItemFolder UnmappedReason = "item_folder"
	UnmappedNewFolder  UnmappedReason = "new_folder"
)

type Unmapped struct {
	Path    string
	Folder  string
	Reason  UnmappedReason
	ItemID  int64 // 0 unless one movie owns the item folder
	Size    int64
	MtimeNs int64
}

// ExtraAdd is a sidecar to record. OwnerPath is the owning media file's
// path after this reconciliation's moves and links.
type ExtraAdd struct {
	OwnerPath       string
	Path            string
	Kind            string
	Managed         bool
	Language        string
	Forced          bool
	HearingImpaired bool
}

// Counts are reported in library.scan_completed (IMP-095).
type Counts struct {
	Scanned       int `json:"scanned"`
	New           int `json:"new"`
	Changed       int `json:"changed"`
	Moved         int `json:"moved"`
	Missing       int `json:"missing"`
	Reappeared    int `json:"reappeared"`
	Deleted       int `json:"deleted"`
	Unmapped      int `json:"unmapped"`
	ExtrasAdded   int `json:"extrasAdded"`
	ExtrasRemoved int `json:"extrasRemoved"`
}

// Result is a pure plan of catalog changes. Applying it never touches disk.
type Result struct {
	Updates    []Update
	Moves      []Move
	Missing    []Known // newly missing
	Reappeared []Update
	Expired    []Known // missing past the grace period: delete
	Links      []Link
	Unmapped   []Unmapped
	// ReplaceUnmapped reports that Unmapped replaces every unmapped row in
	// the scanned scope (full and targeted scans).
	ReplaceUnmapped bool
	ExtrasAdd       []ExtraAdd
	ExtrasRemove    []KnownExtra
	// RootEmpty reports the IMP-079 guard: the root (scanned as a whole)
	// shows none of its catalogued files. Files are still marked missing,
	// which is reversible, but no row is deleted while the root looks empty;
	// the app raises a health issue instead.
	RootEmpty bool
	Counts    Counts
}

func inScope(mode Mode, scope, name string) bool {
	if mode != ModeTargeted {
		return true
	}
	scope = cleanScope(scope)
	return scope == "." || name == scope || strings.HasPrefix(name, scope+"/")
}

// Reconcile compares the catalog with a listing.
func Reconcile(engine releaseparser.Engine, in Input) Result {
	var out Result
	grace := in.Grace
	if grace <= 0 {
		grace = DefaultGrace
	}
	listed := make(map[string]Entry, len(in.Listing.Entries))
	videos := 0
	for _, entry := range in.Listing.Entries {
		listed[entry.Path] = entry
		if entry.Class == ClassVideo {
			videos++
		}
	}
	out.Counts.Scanned = len(in.Listing.Entries)
	byPath := make(map[string]*Known, len(in.Known))
	for i := range in.Known {
		byPath[in.Known[i].Path] = &in.Known[i]
	}

	// Rows whose path no longer holds a file, by key, for move detection.
	gone := map[string]*Known{}
	var absent []*Known
	knownInScope := 0
	for i := range in.Known {
		known := &in.Known[i]
		if !inScope(in.Mode, in.Scope, known.Path) {
			if known.Missing && known.Key != "" {
				gone[known.Key] = known
			}
			continue
		}
		knownInScope++
		if _, ok := listed[known.Path]; ok {
			continue
		}
		absent = append(absent, known)
		if known.Key != "" {
			gone[known.Key] = known
		}
	}
	out.RootEmpty = in.Mode != ModeTargeted && knownInScope > 0 && len(absent) > 0 &&
		(in.Mode == ModeFull && videos == 0 || in.Mode == ModeLight && len(listed) == 0)

	// Moves: a new video whose inode was a catalogued file now absent.
	// Filesystems reuse inodes after a delete, so the key alone is not
	// proof: the size and the recorded mtime (which a rename keeps) must
	// match too. Otherwise the file is new.
	moved := map[int]bool{}
	claimed := map[string]bool{}
	if in.Mode != ModeLight {
		for _, entry := range in.Listing.Entries {
			if entry.Class != ClassVideo || entry.Key == "" || byPath[entry.Path] != nil || in.ReservedVideoPaths[entry.Path] {
				continue
			}
			known := gone[entry.Key]
			if known == nil || moved[known.ID] || !sameFile(known, entry) {
				continue
			}
			moved[known.ID] = true
			claimed[entry.Path] = true
			out.Moves = append(out.Moves, Move{ID: known.ID, ItemID: known.ItemID, From: known.Path, To: entry.Path,
				Size: entry.Size, MtimeNs: entry.MtimeNs, Key: entry.Key})
		}
	}

	// Present paths: changed, reappeared or unchanged (IMP-007).
	for i := range in.Known {
		known := &in.Known[i]
		entry, ok := listed[known.Path]
		if !ok || !inScope(in.Mode, in.Scope, known.Path) {
			continue
		}
		update := Update{ID: known.ID, Path: known.Path, Size: entry.Size, MtimeNs: entry.MtimeNs, Key: entry.Key}
		switch {
		case known.Missing:
			out.Reappeared = append(out.Reappeared, update)
		case known.Size != entry.Size || known.MtimeNs != 0 && known.MtimeNs != entry.MtimeNs ||
			known.Key != "" && entry.Key != "" && known.Key != entry.Key:
			out.Updates = append(out.Updates, update)
			out.Counts.Changed++
		case known.MtimeNs == 0 || known.Key == "" && entry.Key != "":
			update.Quiet = true
			out.Updates = append(out.Updates, update)
		}
	}

	// Absent paths: missing, or deleted after the grace period unless the
	// root looks empty.
	for _, known := range absent {
		if moved[known.ID] {
			continue
		}
		switch {
		case !known.Missing:
			out.Missing = append(out.Missing, *known)
		case !out.RootEmpty && in.NowMs-known.MissingSinceMs >= grace.Milliseconds():
			out.Expired = append(out.Expired, *known)
		}
	}

	if in.Mode != ModeLight {
		out.ReplaceUnmapped = true
		if in.TV {
			reconcileNewTV(engine, &in, &out, byPath, claimed)
		} else {
			reconcileNew(&in, &out, listed, byPath, claimed)
		}
		reconcileExtras(&in, &out, listed)
	}
	out.Counts.Moved = len(out.Moves)
	out.Counts.Missing = len(out.Missing)
	out.Counts.Reappeared = len(out.Reappeared)
	out.Counts.Deleted = len(out.Expired)
	out.Counts.New = len(out.Links)
	out.Counts.Unmapped = len(out.Unmapped)
	out.Counts.ExtrasAdded = len(out.ExtrasAdd)
	out.Counts.ExtrasRemoved = len(out.ExtrasRemove)
	return out
}

// reconcileNew links or lists videos the catalog does not know (IMP-079
// items 3 and 4). A new video in a movie's item folder is auto-accepted only
// when its name identifies that movie and the movie has no present file
// (so it is never an upgrade conflict); otherwise it is unmapped.
func reconcileNew(in *Input, out *Result, listed map[string]Entry, byPath map[string]*Known, claimed map[string]bool) {
	movies := make(map[int64]Movie, len(in.Movies))
	for _, movie := range in.Movies {
		movies[movie.ID] = movie
	}
	folders := map[string][]int64{}
	present := map[int64]bool{}
	missing := map[int]bool{}
	for _, row := range out.Missing {
		missing[row.ID] = true
	}
	for _, row := range out.Expired {
		missing[row.ID] = true
	}
	for _, row := range out.Reappeared {
		present[byPath[row.Path].ItemID] = true
	}
	for _, known := range in.Known {
		folder := path.Dir(known.Path)
		if !slices.Contains(folders[folder], known.ItemID) {
			folders[folder] = append(folders[folder], known.ItemID)
		}
		if !known.Missing && !missing[known.ID] {
			present[known.ItemID] = true
		}
	}
	for _, move := range out.Moves {
		present[move.ItemID] = true
		folder := path.Dir(move.To)
		if !slices.Contains(folders[folder], move.ItemID) {
			folders[folder] = append(folders[folder], move.ItemID)
		}
	}
	entries := slices.Clone(in.Listing.Entries)
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.Path, b.Path) })
	for _, entry := range entries {
		if entry.Class != ClassVideo || byPath[entry.Path] != nil || claimed[entry.Path] || in.ReservedVideoPaths[entry.Path] {
			continue
		}
		folder := path.Dir(entry.Path)
		owners := folders[folder]
		if len(owners) == 0 {
			out.Unmapped = append(out.Unmapped, Unmapped{Path: entry.Path, Folder: folder, Reason: UnmappedNewFolder,
				Size: entry.Size, MtimeNs: entry.MtimeNs})
			continue
		}
		title, year := ParseTitle(path.Base(entry.Path))
		if year == 0 && folder != "." {
			title, year = ParseTitle(path.Base(folder))
		}
		var match []int64
		for _, id := range owners {
			movie, ok := movies[id]
			if ok && movie.Year == year && SameTitle(movie.Title, title) {
				match = append(match, id)
			}
		}
		if len(match) == 1 && !present[match[0]] {
			present[match[0]] = true
			out.Links = append(out.Links, Link{ItemID: match[0], Path: entry.Path, Size: entry.Size, MtimeNs: entry.MtimeNs, Key: entry.Key})
			continue
		}
		unmapped := Unmapped{Path: entry.Path, Folder: folder, Reason: UnmappedItemFolder, Size: entry.Size, MtimeNs: entry.MtimeNs}
		if len(owners) == 1 {
			unmapped.ItemID = owners[0]
		}
		out.Unmapped = append(out.Unmapped, unmapped)
	}
}

// reconcileExtras records sidecars next to present media files and forgets
// catalogued extras that are gone (IMP-072, IMP-077, IMP-086). It reads
// names only. Extras of missing files are kept with their file.
func reconcileExtras(in *Input, out *Result, listed map[string]Entry) {
	owners := map[string]int{} // media path after moves and links → known ID (0 for links)
	for _, known := range in.Known {
		if _, ok := listed[known.Path]; ok && !in.ReservedVideoPaths[known.Path] && inScope(in.Mode, in.Scope, known.Path) {
			owners[known.Path] = known.ID
		}
	}
	movedTo := map[int]string{}
	for _, move := range out.Moves {
		owners[move.To] = move.ID
		movedTo[move.ID] = move.To
	}
	for _, link := range out.Links {
		owners[link.Path] = 0
	}
	want := map[string]ExtraAdd{}
	for _, extra := range MatchExtras(in.Listing.Entries) {
		if _, ok := owners[extra.OwnerPath]; ok {
			want[extra.OwnerPath+"\x00"+extra.Path] = extra
		}
	}
	knownPath := map[int]string{}
	for _, known := range in.Known {
		knownPath[known.ID] = known.Path
	}
	have := map[string]bool{}
	for _, extra := range in.Extras {
		ownerPath, moved := movedTo[extra.MediaFileID]
		if !moved {
			ownerPath = knownPath[extra.MediaFileID]
		}
		if _, ok := owners[ownerPath]; !ok {
			continue // owner missing, out of scope or unknown
		}
		key := ownerPath + "\x00" + extra.Path
		if _, ok := want[key]; ok {
			have[key] = true
			continue
		}
		out.ExtrasRemove = append(out.ExtrasRemove, extra)
	}
	keys := make([]string, 0, len(want))
	for key := range want {
		if !have[key] {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		out.ExtrasAdd = append(out.ExtrasAdd, want[key])
	}
}

// MatchExtras associates sidecars using all videos in the listing, including
// those without a catalog owner. Callers decide which matched owners they track.
func MatchExtras(entries []Entry) []ExtraAdd {
	// Videos (catalogued or not) per folder decide sidecar ownership.
	videos := map[string][]string{}
	for _, entry := range entries {
		if entry.Class == ClassVideo {
			folder := path.Dir(entry.Path)
			videos[folder] = append(videos[folder], path.Base(entry.Path))
		}
	}
	var extras []ExtraAdd
	for _, entry := range entries {
		kind := extraKind(entry.Class)
		if kind == "" {
			continue
		}
		folder := path.Dir(entry.Path)
		if parent := path.Dir(folder); kind == ExtraSubtitle && subtitleDirectory(path.Base(folder)) && len(videos[folder]) == 0 {
			folder = parent
		}
		owner := extraOwner(path.Base(entry.Path), kind, videos[folder])
		if owner == "" {
			continue
		}
		ownerPath := path.Join(folder, owner)
		extra := ExtraAdd{OwnerPath: ownerPath, Path: entry.Path, Kind: kind, Managed: kind == ExtraSubtitle}
		if kind == ExtraSubtitle {
			extra.Language, extra.Forced, extra.HearingImpaired = subtitleTags(strings.TrimSuffix(owner, path.Ext(owner)), path.Base(entry.Path))
		}
		extras = append(extras, extra)
	}
	return extras
}

// sameFile reports whether entry is plausibly known's file under another
// name: same size and the same recorded mtime. A row without a recorded
// mtime cannot be matched safely.
func sameFile(known *Known, entry Entry) bool {
	return known.Size == entry.Size && known.MtimeNs != 0 && known.MtimeNs == entry.MtimeNs
}
