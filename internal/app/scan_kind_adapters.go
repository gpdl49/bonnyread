package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"context"
	"slices"

	"github.com/gpdl49/bonnyread/internal/kinds/movie"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

// scanEventTypes are the events filtered by root scope (EventVisible).
var scanEventTypes = []string{
	string(gen.ScanCompletedEvent), string(gen.UnmappedFoundEvent), string(gen.FileMovedEvent), string(gen.FileDeletedEvent),
	string(gen.SlotMovedEvent), string(gen.RecyclePurgedEvent),
}

func isScanEvent(kind string) bool { return slices.Contains(scanEventTypes, kind) }

// R8d composes the movie and TV deletion notices.
// fileDeletedNotice returns a function that sends file.deleted (IMP-095)
// for a file about to be removed from the library. Call it after the delete,
// in the same transaction.
func fileDeletedNotice(ctx context.Context, tx *store.Tx, file *ent.CatalogFile, television bool, owner int64, reason string) (func() error, error) {
	if !television {
		return movie.MovieDeletedNotice(ctx, tx, file, owner, reason)
	}
	return tv.FileDeletedNotice(ctx, tx, file, reason)
}

// R8d composes the two kind evidence lookups for scanning.
func scanEvidenceName(ctx context.Context, catalog *ent.Client, root *ent.RootFolder, file *ent.CatalogFile, rel string) (string, error) {
	if root.MediaKind == rootfolder.MediaKindTv {
		return importing.TVFileEvidenceName(ctx, catalog, file.ID, rel)
	}
	return movie.ScanEvidenceName(ctx, catalog, file, rel)
}

// fileQuality derives a quality id from a release or file name and an
// optional probe: names decide the source and modifier, the probe the
// resolution (IMP-028). It returns "" when neither tells anything.
func fileQuality(engine releaseparser.Engine, kind rootfolder.MediaKind, name, stored string, info *libraryscan.MediaInfo) string {
	if kind == rootfolder.MediaKindTv {
		return tv.FileQuality(engine, name, stored, info)
	}
	return movie.FileQuality(engine, name, info)
}
