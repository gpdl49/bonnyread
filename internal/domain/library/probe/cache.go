package probe

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/proberesult"
)

// ErrNoProber reports that this node has no ffprobe.
var ErrNoProber = errors.New("no media prober is available")

// File returns the VideoProber result for a library file through the
// database probe cache (06-import.md IMP-010–012). A file is probed only
// when no result is cached for its ContentKey at the current prober schema
// version; a stale result is replaced when read, so a version bump re-probes
// lazily. Every consumer goes through here and never runs its own probe.
func File(ctx context.Context, db *store.Store, prober func() libraryscan.Prober, root *ent.RootFolder, entry libraryscan.Entry) (libraryscan.MediaInfo, error) {
	path := filepath.Join(root.Path, filepath.FromSlash(entry.Path))
	key, err := libraryscan.ContentKey(path, entry)
	if err != nil {
		return libraryscan.MediaInfo{}, err
	}
	cached, err := db.Catalog.ProbeResult.Query().Where(proberesult.ContentKeyEQ(key)).Only(ctx)
	switch {
	case err == nil && cached.SchemaVersion >= libraryscan.ProbeSchemaVersion:
		var info libraryscan.MediaInfo
		if err := json.Unmarshal(cached.Result, &info); err == nil {
			return info, nil
		}
	case err != nil && !ent.IsNotFound(err):
		return libraryscan.MediaInfo{}, err
	}
	run := prober()
	if run == nil {
		return libraryscan.MediaInfo{}, ErrNoProber
	}
	info, err := run.Probe(ctx, path)
	if err != nil {
		return libraryscan.MediaInfo{}, err
	}
	if err := storeProbe(ctx, db.Catalog, key, cached, info); err != nil {
		return libraryscan.MediaInfo{}, err
	}
	return info, nil
}

// ErrSourceGone reports that an import's source file no longer exists.
var ErrSourceGone = errors.New("import source is gone")

// Source returns the VideoProber result for an import's source file,
// relative to the download directory as placement reads it, through the
// probe cache (IMP-010–012). A hardlinked import keeps the
// ContentKey, so the library scan later reads the same row.
func Source(ctx context.Context, db *store.Store, prober func() libraryscan.Prober, downloadDir, source string) (libraryscan.MediaInfo, error) {
	if !filepath.IsLocal(source) || downloadDir == "" {
		return libraryscan.MediaInfo{}, errors.New("import source is not inside the download directory")
	}
	dir, err := os.OpenRoot(downloadDir)
	if err != nil {
		return libraryscan.MediaInfo{}, err
	}
	defer dir.Close()
	entry, ok, err := libraryscan.Stat(dir, source)
	if errors.Is(err, fs.ErrNotExist) || err == nil && !ok {
		return libraryscan.MediaInfo{}, ErrSourceGone
	}
	if err != nil {
		return libraryscan.MediaInfo{}, err
	}
	source = filepath.Join(downloadDir, source)
	key, err := libraryscan.ContentKey(source, entry)
	if err != nil {
		return libraryscan.MediaInfo{}, err
	}
	cached, err := db.Catalog.ProbeResult.Query().Where(proberesult.ContentKeyEQ(key)).Only(ctx)
	switch {
	case err == nil && cached.SchemaVersion >= libraryscan.ProbeSchemaVersion:
		var info libraryscan.MediaInfo
		if err := json.Unmarshal(cached.Result, &info); err == nil {
			return info, nil
		}
	case err != nil && !ent.IsNotFound(err):
		return libraryscan.MediaInfo{}, err
	}
	run := prober()
	if run == nil {
		return libraryscan.MediaInfo{}, ErrNoProber
	}
	info, err := run.Probe(ctx, source)
	if err != nil {
		return libraryscan.MediaInfo{}, err
	}
	return info, storeProbe(ctx, db.Catalog, key, cached, info)
}

// storeProbe writes a probe result for key, replacing a stale row. Two
// nodes that miss at once both probe; the unique key keeps one row.
func storeProbe(ctx context.Context, catalog *ent.Client, key string, cached *ent.ProbeResult, info libraryscan.MediaInfo) error {
	data, err := json.Marshal(info)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	update := func() error {
		return catalog.ProbeResult.Update().Where(proberesult.ContentKeyEQ(key)).
			SetSchemaVersion(libraryscan.ProbeSchemaVersion).SetResult(data).SetProbedAt(now).Exec(ctx)
	}
	if cached != nil {
		return update()
	}
	err = catalog.ProbeResult.Create().SetContentKey(key).SetSchemaVersion(libraryscan.ProbeSchemaVersion).
		SetResult(data).SetProbedAt(now).Exec(ctx)
	if ent.IsConstraintError(err) {
		return update()
	}
	return err
}

// Cached returns a library file's cached probe result without probing
// or touching the filesystem: the ContentKey of a file with a stable inode
// is its stored file key, size and mtime (IMP-011). It returns nil when the
// file has no stable key or no current result is cached.
func Cached(ctx context.Context, client *ent.Client, file *ent.CatalogFile) *libraryscan.MediaInfo {
	if key := fileContentKey(file); key != "" {
		row, err := client.ProbeResult.Query().Where(proberesult.ContentKeyEQ(key)).Only(ctx)
		if err == nil {
			return cachedInfo(row)
		}
	}
	return nil
}

// CachedFiles reads cached probes for a batch of library files without probing them.
func CachedFiles(ctx context.Context, client *ent.Client, files []*ent.CatalogFile) (map[int64]*libraryscan.MediaInfo, error) {
	keys := make(map[string][]int64)
	for _, file := range files {
		if key := fileContentKey(file); key != "" {
			keys[key] = append(keys[key], file.ID)
		}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	unique := make([]string, 0, len(keys))
	for key := range keys {
		unique = append(unique, key)
	}
	out := make(map[int64]*libraryscan.MediaInfo, len(files))
	for batch := range slices.Chunk(unique, 500) {
		rows, err := client.ProbeResult.Query().Where(proberesult.ContentKeyIn(batch...)).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			info := cachedInfo(row)
			for _, id := range keys[row.ContentKey] {
				out[id] = info
			}
		}
	}
	return out, nil
}

func fileContentKey(file *ent.CatalogFile) string {
	if file == nil || file.FileKey == nil || *file.FileKey == "" {
		return ""
	}
	key, _ := libraryscan.ContentKey("", libraryscan.Entry{Key: *file.FileKey, Size: file.SizeBytes, MtimeNs: file.MtimeNs})
	return key
}

func cachedInfo(row *ent.ProbeResult) *libraryscan.MediaInfo {
	if row.SchemaVersion < libraryscan.ProbeSchemaVersion {
		return nil
	}
	var info libraryscan.MediaInfo
	if json.Unmarshal(row.Result, &info) != nil {
		return nil
	}
	return &info
}
