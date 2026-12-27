// Package extract unpacks a finished download's archives into a
// bonnyread-owned staging directory (05-downloads §10, DLD-068–DLD-073).
//
// The client's payload is only read: output goes to
// <staging root>/<download id>.partial and is renamed to <download id> on
// success, so an importer never sees partial output and a crashed attempt
// leaves nothing behind. Extraction uses golift.io/xtractr with the DLD-072
// limits, and every failure is a typed *Error with a DLD-073 reason.
package extract

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golift.io/xtractr"
)

// Mode is a download client's extraction setting (05-downloads data model).
type Mode string

const (
	ModeAuto   Mode = "auto"
	ModeAlways Mode = "always"
	ModeNever  Mode = "never"
)

// Media kinds with their own limits (DLD-072).
const (
	KindMovie = "movie"
	KindTV    = "tv"
	KindMusic = "music"
	KindBook  = "book"
	KindComic = "comic"
)

// Limits are the DLD-072 extraction caps. MaxBytes and MaxFiles cover the
// whole download, nested archives included; MaxRatio applies per archive.
type Limits struct {
	MaxBytes       uint64
	MaxFiles       int
	MaxRatio       float64
	MaxNested      int
	ExtrasMaxDepth int
}

const gigabyte = 1 << 30

// DefaultLimits returns the DLD-072 defaults for a media kind.
func DefaultLimits(kind string) Limits {
	limits := Limits{MaxFiles: 1000, MaxRatio: 5, MaxNested: 8, ExtrasMaxDepth: 3}
	switch kind {
	case KindTV:
		limits.MaxBytes = 20 * gigabyte
	case KindMusic:
		limits.MaxBytes = 4 * gigabyte
	case KindBook, KindComic:
		limits.MaxBytes = 1 * gigabyte
	default:
		limits.MaxBytes = 75 * gigabyte
	}
	return limits
}

// mediaContainers are archive extensions that are media for a kind and are
// never extracted (DLD-066, DLD-068): disc images for video, comic archives.
var mediaContainers = map[string][]string{
	KindMovie: {".iso", ".img"},
	KindTV:    {".iso", ".img"},
	KindComic: {".cbz", ".cbr", ".cb7", ".cbt"},
}

// Find lists the first volume of every archive under payload (a file or a
// directory) that is not a media container for kind. Symbolic links are
// never listed.
func Find(payload, kind string) []string {
	exclude := xtractr.Exclude(mediaContainers[kind])
	found := xtractr.FindCompressedFiles(xtractr.Filter{Path: payload, ExcludeSuffix: exclude})
	var archives []string
	for _, list := range found {
		archives = append(archives, list...)
	}
	slices.Sort(archives)
	return slices.Compact(archives)
}

// Needed reports whether a completed download needs extraction (DLD-068):
// the mode is always, or auto and the client does not unpack itself, and
// the payload holds archives that are not media containers.
func Needed(mode Mode, clientUnpacks bool, archives []string) bool {
	if len(archives) == 0 {
		return false
	}
	switch mode {
	case ModeAlways:
		return true
	case ModeNever:
		return false
	default:
		return !clientUnpacks
	}
}

// Request is one extraction attempt.
type Request struct {
	// ID is the Download id; it names the staging directory.
	ID string
	// Payload is the client's output path (file or directory). It is never
	// written.
	Payload string
	// Kind selects the media containers to skip.
	Kind    string
	Staging Staging
	// Passwords are tried in order (see Passwords).
	Passwords []string
	Limits    Limits
	// Reserve is the free space that must remain after extraction (DLD-071).
	Reserve uint64
	// Free reports free bytes at a path. Nil uses the filesystem.
	Free func(string) (uint64, error)
	// Progress, when set, receives the bytes written so far and the
	// expected total.
	Progress func(written, total uint64)
}

// Result describes a successful extraction.
type Result struct {
	// Dir is the final staging directory, <root>/<id>.
	Dir string
	// Bytes is the uncompressed size written, nested archives included.
	Bytes uint64
	// Files are the extracted regular files, relative to Dir.
	Files   []string
	Elapsed time.Duration
}

// Run performs one extraction attempt (DLD-070–DLD-073). It always starts
// by deleting any previous output for the download. On failure the partial
// directory is removed and the error is an *Error.
func Run(ctx context.Context, req Request) (Result, error) {
	started := time.Now()
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	partial, err := req.Staging.Prepare(req.ID)
	if err != nil {
		return Result{}, wrap(ReasonIO, err)
	}
	result, err := run(ctx, req, partial)
	if err != nil {
		_ = os.RemoveAll(partial)
		return Result{}, err
	}
	dir, err := req.Staging.Commit(req.ID)
	if err != nil {
		_ = os.RemoveAll(partial)
		return Result{}, wrap(ReasonIO, err)
	}
	result.Dir, result.Elapsed = dir, time.Since(started)
	return result, nil
}

func run(ctx context.Context, req Request, partial string) (Result, error) {
	archives := Find(req.Payload, req.Kind)
	if len(archives) == 0 {
		return Result{}, wrap(ReasonUnsupported, xtractr.ErrNoCompressedFiles)
	}
	need, err := UncompressedSize(archives, req.Passwords)
	if err != nil {
		return Result{}, err
	}
	free := req.Free
	if free == nil {
		free = freeBytes
	}
	available, err := free(req.Staging.Root)
	if err != nil {
		return Result{}, wrap(ReasonIO, err)
	}
	if need+req.Reserve > available {
		return Result{}, &Error{Reason: ReasonDiskFull, Err: fmt.Errorf("need %d bytes plus a %d byte reserve, %d free", need, req.Reserve, available)}
	}
	if req.Limits.MaxBytes > 0 && need > req.Limits.MaxBytes {
		return Result{}, &Error{Reason: ReasonLimitExceeded, Err: fmt.Errorf("%w: archives declare %d bytes", xtractr.ErrMaxBytes, need)}
	}
	budget := &budget{limits: req.Limits, total: need, progress: req.Progress}
	for _, archive := range archives {
		rel, err := filepath.Rel(payloadDir(req.Payload), filepath.Dir(archive))
		if err != nil || !filepath.IsLocal(rel) && rel != "." {
			return Result{}, wrap(ReasonUnsupported, fmt.Errorf("archive %q is outside the payload", archive))
		}
		if err := budget.extract(ctx, archive, filepath.Join(partial, rel), req.Passwords); err != nil {
			return Result{}, err
		}
	}
	if err := budget.nested(ctx, partial, req.Kind, req.Passwords); err != nil {
		return Result{}, err
	}
	files, err := listFiles(partial)
	if err != nil {
		return Result{}, wrap(ReasonIO, err)
	}
	return Result{Bytes: budget.written, Files: files}, nil
}

func payloadDir(payload string) string {
	if info, err := os.Stat(payload); err == nil && !info.IsDir() {
		return filepath.Dir(payload)
	}
	return payload
}

// budget shares MaxBytes and MaxFiles across every archive of a download.
type budget struct {
	limits   Limits
	total    uint64
	written  uint64
	files    int
	nestedN  int
	progress func(written, total uint64)
}

func (b *budget) extract(ctx context.Context, archive, output string, passwords []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(output, 0o750); err != nil {
		return wrap(ReasonIO, err)
	}
	file := &xtractr.XFile{
		FilePath: archive, OutputDir: output, Passwords: passwords,
		FileMode: 0o640, DirMode: 0o750, MaxRatio: b.limits.MaxRatio,
	}
	if b.limits.MaxBytes > 0 {
		if b.written >= b.limits.MaxBytes {
			return &Error{Reason: ReasonLimitExceeded, Err: xtractr.ErrMaxBytes}
		}
		file.MaxBytes = b.limits.MaxBytes - b.written
	}
	if b.limits.MaxFiles > 0 {
		if b.files >= b.limits.MaxFiles {
			return &Error{Reason: ReasonLimitExceeded, Err: xtractr.ErrMaxFiles}
		}
		file.MaxFiles = b.limits.MaxFiles - b.files
	}
	base := b.written
	if b.progress != nil {
		file.Progress = func(p xtractr.Progress) {
			b.progress(base+p.Wrote, max(b.total, base+p.Wrote))
		}
	}
	file.SetLogger(xtractr.NoLogger())
	size, list, _, err := file.Extract()
	b.written += size
	b.files += len(list)
	if err != nil {
		return classify(err)
	}
	return nil
}

// nested extracts archives found in the output, up to ExtrasMaxDepth folders
// deep and MaxNested archives in total; each inner archive is removed once
// extracted because it lives in staging.
func (b *budget) nested(ctx context.Context, partial, kind string, passwords []string) error {
	seen := map[string]bool{}
	for {
		filter := xtractr.Filter{Path: partial, ExcludeSuffix: xtractr.Exclude(mediaContainers[kind])}
		if b.limits.ExtrasMaxDepth > 0 {
			filter.MaxDepth = b.limits.ExtrasMaxDepth + 1
		}
		var inner []string
		for _, list := range xtractr.FindCompressedFiles(filter) {
			for _, archive := range list {
				if !seen[archive] {
					inner = append(inner, archive)
				}
			}
		}
		if len(inner) == 0 {
			return nil
		}
		slices.Sort(inner)
		for _, archive := range inner {
			seen[archive] = true
			b.nestedN++
			if b.limits.MaxNested > 0 && b.nestedN > b.limits.MaxNested {
				return &Error{Reason: ReasonLimitExceeded, Err: fmt.Errorf("%w: more than %d nested archives", xtractr.ErrMaxNested, b.limits.MaxNested)}
			}
			volumes := volumesOf(archive)
			if err := b.extract(ctx, archive, filepath.Dir(archive), passwords); err != nil {
				return err
			}
			for _, volume := range volumes {
				if err := os.Remove(volume); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return wrap(ReasonIO, err)
				}
			}
		}
	}
}

// volumesOf lists an archive and its sibling volumes (name.partNN.rar,
// name.rNN, name.7z.NNN, name.zNN) so nested sets are removed together.
func volumesOf(archive string) []string {
	dir, base := filepath.Dir(archive), filepath.Base(archive)
	stem := strings.ToLower(base)
	for _, suffix := range []string{".part1.rar", ".part01.rar", ".part001.rar", ".rar", ".7z.001", ".7z", ".zip"} {
		if strings.HasSuffix(stem, suffix) {
			stem = stem[:len(stem)-len(suffix)]
			break
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{archive}
	}
	volumes := []string{archive}
	for _, entry := range entries {
		name := strings.ToLower(entry.Name())
		if entry.Name() == base || !entry.Type().IsRegular() || !strings.HasPrefix(name, stem+".") {
			continue
		}
		rest := name[len(stem)+1:]
		if isVolumeSuffix(rest) {
			volumes = append(volumes, filepath.Join(dir, entry.Name()))
		}
	}
	return volumes
}

func isVolumeSuffix(rest string) bool {
	digits := func(s string) bool {
		return s != "" && strings.Trim(s, "0123456789") == ""
	}
	switch {
	case strings.HasPrefix(rest, "part") && strings.HasSuffix(rest, ".rar"):
		return digits(strings.TrimSuffix(strings.TrimPrefix(rest, "part"), ".rar"))
	case len(rest) >= 2 && (rest[0] == 'r' || rest[0] == 'z'):
		return digits(rest[1:])
	case strings.HasPrefix(rest, "7z."):
		return digits(rest[3:])
	}
	return false
}

func listFiles(dir string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	return files, err
}

// Passwords returns the DLD-072 password order: the indexer's password, the
// global list, then a {{password}} embedded in the release name. Blank and
// repeated values are dropped.
func Passwords(indexer string, global []string, releaseTitle string) []string {
	var out []string
	add := func(value string) {
		if value != "" && !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	add(indexer)
	for _, value := range global {
		add(value)
	}
	if start := strings.Index(releaseTitle, "{{"); start >= 0 {
		if end := strings.Index(releaseTitle[start+2:], "}}"); end >= 0 {
			add(releaseTitle[start+2 : start+2+end])
		}
	}
	return out
}
