package storetest

import (
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TVSeriesFixture is an invented series. Every call returns separate memory.
func TVSeriesFixture() model.TVCatalogSeries {
	return model.TVCatalogSeries{
		TVDBID: 900, Title: "The Paper Lighthouse", Year: new(2024), OriginalLanguage: "eng",
		Airing: &testEpisodeAiring{OriginalCountry: "usa", AirsTime: "23:30"},
		Seasons: []model.TVCatalogSeason{
			{TVDBID: 910, Number: 0, Episodes: []model.TVCatalogEpisode{
				{TVDBID: 920, Title: "Keeper's Log", Number: 1, AiredBeforeSeason: new(1), AiredBeforeEpisode: new(2)},
				{TVDBID: 921, Title: "Afterglow", Number: 2, AbsoluteNumber: new(3), AiredAfterSeason: new(1)},
			}},
			{TVDBID: 911, Number: 1, Title: "Fog", Episodes: []model.TVCatalogEpisode{
				{TVDBID: 930, Title: "First Lamp", Number: 1, AbsoluteNumber: new(1), AirDate: new("2024-07-15")},
				{TVDBID: 931, Number: 2, AbsoluteNumber: new(2), AirDate: new("2024-11-04")},
			}},
			{TVDBID: 912, Number: 2, Title: " ", Episodes: []model.TVCatalogEpisode{{TVDBID: 940, Title: "\t", Number: 1}}},
		},
	}
}

type testEpisodeAiring struct {
	OriginalCountry, AirsTime string
}

func (airing *testEpisodeAiring) ReleaseAt(date *string) (*time.Time, error) {
	if date == nil {
		return nil, nil
	}
	if airing.OriginalCountry != "usa" {
		return nil, errors.New("unknown fixture country")
	}
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		return nil, err
	}
	stamp := *date + " " + airing.AirsTime
	at, err := time.ParseInLocation("2006-01-02 15:04", stamp, zone)
	if err != nil || at.Format("2006-01-02 15:04") != stamp {
		return nil, errors.New("invalid fixture air time")
	}
	return new(at.UTC()), nil
}

// SeedTVSeries inserts a fresh synthetic fixture into the caller's transaction.
func SeedTVSeries(t testing.TB, ctx context.Context, catalog *ent.Client, input model.TVCatalogSeries) (*ent.Entity, error) {
	t.Helper()
	series, err := catalogrow.CreateTVSeries(ctx, catalog, catalogrow.TVSeriesInput{
		TVDBID: input.TVDBID, Title: input.Title, Year: input.Year, OriginalLanguage: input.OriginalLanguage,
	})
	if err != nil {
		return nil, err
	}
	for _, season := range input.Seasons {
		name := season.Title
		if strings.TrimSpace(name) == "" {
			name = "Season " + strconv.Itoa(season.Number)
			if season.Number == 0 {
				name = "Specials"
			}
		}
		row, err := catalogrow.CreateTVSeason(ctx, catalog, series, catalogrow.TVSeasonInput{TVDBID: season.TVDBID, Number: season.Number, Title: name})
		if err != nil {
			return nil, err
		}
		for _, episode := range season.Episodes {
			name := episode.Title
			if strings.TrimSpace(name) == "" {
				name = "TBA"
			}
			var released *time.Time
			if episode.AirDate != nil {
				released, err = input.Airing.ReleaseAt(episode.AirDate)
				if err != nil {
					return nil, err
				}
			}
			if _, err := catalogrow.CreateTVEpisode(ctx, catalog, row, catalogrow.TVEpisodeInput{
				TVDBID: episode.TVDBID, Title: name, EpisodeNumber: episode.Number, AbsoluteNumber: episode.AbsoluteNumber,
				AirDate: episode.AirDate, ReleaseAt: released, RuntimeMin: episode.RuntimeMin,
				AiredBeforeSeason: episode.AiredBeforeSeason, AiredBeforeEpisode: episode.AiredBeforeEpisode, AiredAfterSeason: episode.AiredAfterSeason,
			}); err != nil {
				return nil, err
			}
		}
	}
	return series, nil
}

// SeedTVItemSlot sets up a series placement on its first episode for a storage
// fixture. Older migration fixtures have no intents table.
func SeedTVItemSlot(ctx context.Context, catalog *ent.Client, seriesID, episodeID, profileID int64,
	rootID, slotID, path string, recordIntent bool) (*ent.ItemSlot, error) {
	libraryTitle, err := catalog.Title.Query().Where(title.EntityIDEQ(seriesID), title.MediaKindEQ(title.MediaKindTv)).Only(ctx)
	if ent.IsNotFound(err) {
		libraryTitle, err = catalog.Title.Create().SetKind(title.KindSeries).SetMediaKind(title.MediaKindTv).
			SetEntityID(seriesID).SetSeriesType(title.SeriesTypeStandard).Save(ctx)
	}
	if err != nil {
		return nil, err
	}
	placement, err := catalog.TitleSlot.Query().Where(titleslot.HasTitleWith(title.IDEQ(libraryTitle.ID)), titleslot.SlotDefinitionIDEQ(slotID)).Only(ctx)
	if ent.IsNotFound(err) {
		placement, err = catalog.TitleSlot.Create().SetTitle(libraryTitle).SetRootFolderID(rootID).
			SetSlotDefinitionID(slotID).SetQualityProfileID(profileID).SetPath(path).Save(ctx)
		if err == nil && recordIntent {
			_, err = catalogrow.EnsureTitleIntent(ctx, catalog, libraryTitle, model.OriginManual, slotID, "")
		}
	}
	if err != nil {
		return nil, err
	}
	return catalog.ItemSlot.Create().SetItemID(episodeID).SetTitleSlot(placement).
		SetSlotDefinitionID(slotID).SetMonitored(true).Save(ctx)
}
