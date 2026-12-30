package app

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/proberesult"
)

// errNoProber reports that this node has no ffprobe.
var errNoProber = errors.New("no media prober is available")

// probeFile returns the VideoProber result for a library file through the
// database probe cache (06-import.md IMP-010–012). A file is probed only
// when no result is cached for its ContentKey at the current prober schema
// version; a stale result is replaced when read, so a version bump re-probes
// lazily. Every consumer goes through here and never runs its own probe.
func (app *App) probeFile(ctx context.Context, root *ent.RootFolder, entry libraryscan.Entry) (libraryscan.MediaInfo, error) {
	path := filepath.Join(root.Path, filepath.FromSlash(entry.Path))
	key, err := libraryscan.ContentKey(path, entry)
	if err != nil {
		return libraryscan.MediaInfo{}, err
	}
	cached, err := app.store.Catalog.ProbeResult.Query().Where(proberesult.ContentKeyEQ(key)).Only(ctx)
	switch {
	case err == nil && cached.SchemaVersion >= libraryscan.ProbeSchemaVersion:
		var info libraryscan.MediaInfo
		if err := json.Unmarshal(cached.Result, &info); err == nil {
			return info, nil
		}
	case err != nil && !ent.IsNotFound(err):
		return libraryscan.MediaInfo{}, err
	}
	if app.scans == nil || app.scans.prober == nil {
		return libraryscan.MediaInfo{}, errNoProber
	}
	info, err := app.scans.prober.Probe(ctx, path)
	if err != nil {
		return libraryscan.MediaInfo{}, err
	}
	if err := app.storeProbe(ctx, key, cached, info); err != nil {
		return libraryscan.MediaInfo{}, err
	}
	return info, nil
}
