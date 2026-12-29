package store

import (
	"slices"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/edition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const editionTrackMigration = "_edition_track.sql"

// The Edition and Track schema must stay expand-only without a D25 exception,
// so N-1 nodes keep running beside it (ARC-049, E1.5).
func TestEditionTrackMigrationIsExpandOnly(t *testing.T) {
	for _, engine := range []string{dialect.SQLite, dialect.Postgres} {
		dir, err := catalogMigrationDir(engine)
		if err != nil {
			t.Fatal(err)
		}
		files, err := dir.Files()
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, file := range files {
			if strings.HasSuffix(file.Name(), editionTrackMigration) {
				found = true
				if strings.Contains(string(file.Bytes()), prereleaseException) {
					t.Errorf("%s: %s uses a D25 exception", engine, file.Name())
				}
				if err := LintCatalogMigration(file.Name(), file.Bytes(), false); err != nil {
					t.Errorf("%s: %v", engine, err)
				}
			}
		}
		if !found {
			t.Errorf("%s: missing the edition and track migration", engine)
		}
	}
}

func TestEditionAndTrackSchema(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx := t.Context()
		s, err := OpenConfigured(ctx, t.TempDir(), config, BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		c := s.Catalog

		artist := c.Entity.Create().SetKind(entity.KindArtist).SetTitle("Synthetic Artist").
			SetSortTitle("synthetic artist").SetCleanTitle("synthetic artist").SaveX(ctx)
		album := c.Item.Create().SetKind(item.KindAlbum).SetTitle("Synthetic Album").SetCleanTitle("synthetic album").
			SetSortKey(0).SetContainerID(artist.ID).SaveX(ctx)
		release := c.Edition.Create().SetItemID(album.ID).SetKind(edition.KindAlbumRelease).SetTitle("Synthetic Album").
			SetMedia([]model.Medium{{Number: 1, Format: "CD"}}).SetStatus(edition.StatusOfficial).SetTrackCount(2).SaveX(ctx)
		first := c.Track.Create().SetEditionID(release.ID).SetMedium(1).SetPosition(1).SetNumberText("1").
			SetTitle("First").SetArtistID(artist.ID).SaveX(ctx)
		c.Track.Create().SetEditionID(release.ID).SetMedium(1).SetPosition(2).SetTitle("Second").ExecX(ctx)
		if _, err := c.Track.Create().SetEditionID(release.ID).SetMedium(1).SetPosition(1).SetTitle("Again").Save(ctx); err == nil {
			t.Error("a second track at the same medium and position was accepted")
		}

		c.RootFolder.Create().SetID("music").SetPath("/library/music").SetMediaKind(rootfolder.MediaKindMusic).
			SetMarker(uuid.New()).ExecX(ctx)
		c.SlotDefinition.Create().SetID("music-lossless").SetMediaKind("music").SetName("Lossless").
			SetQualityFamily("audio").SetScoreDomain("music").SetDiscriminator("lossless").ExecX(ctx)
		owner := c.Title.Create().SetKind(title.KindArtist).SetMediaKind(title.MediaKindMusic).SetEntityID(artist.ID).SaveX(ctx)
		titleSlot := c.TitleSlot.Create().SetTitleID(owner.ID).SetSlotDefinitionID("music-lossless").
			SetRootFolderID("music").SetPath("Synthetic Artist").SetQualityProfileID(1).SaveX(ctx)
		slot := c.ItemSlot.Create().SetItemID(album.ID).SetTitleSlotID(titleSlot.ID).SetSlotDefinitionID("music-lossless").
			SetTargetEditionID(release.ID).SaveX(ctx)
		if slot.EditionLocked || slot.TargetEditionID == nil || *slot.TargetEditionID != release.ID {
			t.Errorf("item slot = %+v", slot)
		}

		file := c.CatalogFile.Create().SetRootFolderID("music").SetTitleSlotID(titleSlot.ID).
			SetPath("Synthetic Artist/Synthetic Album/01.flac").SetSizeBytes(1).SetPart(1).SetPartCount(2).
			SetQualityFamily("audio").SaveX(ctx)
		link := c.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(slot.ID).SetEditionID(release.ID).
			SetTrackID(first.ID).SetPart(1).SetCoverage(&model.LinkCoverage{SpecialVersion: "tpb"}).SaveX(ctx)

		link = c.CatalogFileLink.GetX(ctx, link.ID)
		if link.EditionID == nil || *link.EditionID != release.ID || link.TrackID == nil || *link.TrackID != first.ID ||
			link.Part == nil || *link.Part != 1 || link.Coverage == nil || link.Coverage.SpecialVersion != "tpb" {
			t.Errorf("file link = %+v", link)
		}
		media := c.Edition.GetX(ctx, release.ID).Media
		if !slices.Equal(media, []model.Medium{{Number: 1, Format: "CD"}}) {
			t.Errorf("media = %+v", media)
		}

		// Removing the item takes its editions and tracks with it.
		c.CatalogFileLink.DeleteOneID(link.ID).ExecX(ctx)
		c.ItemSlot.DeleteOneID(slot.ID).ExecX(ctx)
		c.Item.DeleteOneID(album.ID).ExecX(ctx)
		if n := c.Edition.Query().CountX(ctx) + c.Track.Query().CountX(ctx); n != 0 {
			t.Errorf("editions and tracks left = %d", n)
		}
	})
}
