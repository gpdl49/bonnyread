package libraryscan

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogextrafile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/subtitle"
)

// ReconcileEmbeddedSubtitles applies a completed probe in the caller's catalog
// transaction. Pass nil for an absent probe. A failed probe may contain partial
// results, so it is ignored even when info is present.
func ReconcileEmbeddedSubtitles(ctx context.Context, tx *store.Tx, file *ent.CatalogFile, info *MediaInfo, probeErr error) error {
	if info == nil || probeErr != nil {
		return nil
	}
	if file == nil {
		return errors.New("subtitle probe requires a catalog file")
	}
	if _, err := tx.Catalog.CatalogFile.Query().Where(catalogfile.ID(file.ID)).OnlyID(ctx); err != nil {
		return err
	}
	tracks := info.SubtitleStreams
	seen := make(map[int]bool, len(tracks))
	for _, track := range tracks {
		if track.Index < 0 || seen[track.Index] {
			return fmt.Errorf("invalid or repeated subtitle stream index %d", track.Index)
		}
		seen[track.Index] = true
	}
	client := tx.Catalog.Subtitle
	rows, err := client.Query().Where(subtitle.MediaFileIDEQ(file.ID), subtitle.OriginEQ(subtitle.OriginEmbedded)).All(ctx)
	if err != nil {
		return err
	}
	existing := make(map[int]*ent.Subtitle, len(rows))
	for _, row := range rows {
		if seen[*row.StreamIndex] {
			existing[*row.StreamIndex] = row
		} else if err := client.DeleteOne(row).Exec(ctx); err != nil {
			return err
		}
	}
	for _, track := range tracks {
		format := subtitleFormat(track.Codec)
		language := track.Language
		if language == "" {
			language = "und"
		}
		row := existing[track.Index]
		if row == nil {
			err = client.Create().SetMediaFileID(file.ID).SetOrigin(subtitle.OriginEmbedded).SetStreamIndex(track.Index).
				SetFormat(format).SetLanguage(language).SetHi(track.HearingImpaired).SetForced(track.Forced).SetIsDefault(track.Default).Exec(ctx)
		} else if row.Format != format || row.Language != language || row.Hi != track.HearingImpaired || row.Forced != track.Forced || row.IsDefault != track.Default {
			err = client.UpdateOne(row).SetFormat(format).SetLanguage(language).SetHi(track.HearingImpaired).
				SetForced(track.Forced).SetIsDefault(track.Default).Exec(ctx)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func subtitleFormat(codec string) string {
	switch codec {
	case "subrip":
		return "srt"
	case "hdmv_pgs_subtitle":
		return "pgs"
	case "dvd_subtitle":
		return "vobsub"
	case "webvtt":
		return "vtt"
	default:
		return codec
	}
}

// IndexSubtitleSidecar records the observed sidecar and its shared subtitle
// row together. Each caller holds the catalog transaction lock.
func IndexSubtitleSidecar(ctx context.Context, tx *store.Tx, file *ent.CatalogFile, observed ExtraAdd) error {
	extras := tx.Catalog.CatalogExtraFile
	extra, err := extras.Query().Where(catalogextrafile.PathEQ(observed.Path),
		catalogextrafile.HasSubtitleWith(subtitle.HasMediaFileWith(catalogfile.RootFolderIDEQ(file.RootFolderID)))).
		WithSubtitle().Only(ctx)

	language := observed.Language
	if language == "" {
		language = "und"
	}
	format := strings.TrimPrefix(strings.ToLower(path.Ext(observed.Path)), ".")
	switch {
	case ent.IsNotFound(err):
		row, err := tx.Catalog.Subtitle.Create().SetMediaFileID(file.ID).
			SetOrigin(subtitle.OriginExternal).SetLanguage(language).SetFormat(format).
			SetForced(observed.Forced).SetHi(observed.HearingImpaired).Save(ctx)
		if err != nil {
			return err
		}
		return extras.Create().SetSubtitleID(row.ID).SetPath(observed.Path).
			SetKind(catalogextrafile.KindSubtitle).SetManaged(true).Exec(ctx)
	case err != nil:
		return err
	}
	row := extra.Edges.Subtitle
	// An indexed sidecar keeps its owner and acquisition metadata.
	if row.MediaFileID == file.ID && row.Origin == subtitle.OriginExternal &&
		(row.Language != language || row.Format != format || row.Forced != observed.Forced || row.Hi != observed.HearingImpaired) {
		return row.Update().SetLanguage(language).SetFormat(format).
			SetForced(observed.Forced).SetHi(observed.HearingImpaired).Exec(ctx)
	}
	return nil
}
