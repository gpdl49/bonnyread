package app

import (
	"context"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettingspreset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingpreset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualitysizepreset"
	"github.com/oapi-codegen/nullable"
)

// The materialised presets of the linked profile databases (07-profiles
// PRF-078), ordered by media kind and name.

var _ httpapi.PresetBackend = (*App)(nil)

// presetText is null for an empty field: it belongs to the other media kind,
// or upstream's value is unknown.
func presetText(value string) nullable.Nullable[string] {
	if value == "" {
		return nullable.NewNullNullable[string]()
	}
	return nullable.NewNullableWithValue(value)
}

func (app *App) ListNamingPresets(ctx context.Context, mediaKind *string) (gen.NamingPresets, error) {
	body := gen.NamingPresets{Items: []gen.NamingPreset{}}
	query := app.store.Catalog.NamingPreset.Query()
	if mediaKind != nil {
		query.Where(namingpreset.KindEQ(namingpreset.Kind(*mediaKind)))
	}
	rows, err := query.Order(ent.Asc(namingpreset.FieldKind, namingpreset.FieldName)).All(ctx)
	if err != nil {
		return body, err
	}
	for _, r := range rows {
		body.Items = append(body.Items, gen.NamingPreset{
			Id: r.ID, MediaKind: string(r.Kind), Name: r.Name, Origin: gen.NamingPresetOrigin(r.Origin),
			EntityId: r.PcdEntityID, Version: r.Version,
			Rename: r.Rename, ReplaceIllegalCharacters: r.ReplaceIllegalCharacters,
			ColonReplacement: presetText(r.ColonReplacementFormat), CustomColonReplacement: presetText(r.CustomColonReplacementFormat),
			MovieFormat: presetText(r.MovieFormat), MovieFolderFormat: presetText(r.MovieFolderFormat),
			StandardFormat: presetText(r.StandardEpisodeFormat), DailyFormat: presetText(r.DailyEpisodeFormat),
			AnimeFormat: presetText(r.AnimeEpisodeFormat), TitleFolderFormat: presetText(r.SeriesFolderFormat),
			SeasonFolderFormat: presetText(r.SeasonFolderFormat), MultiStyle: presetText(r.MultiEpisodeStyle),
		})
	}
	return body, nil
}

func (app *App) ListMediaSettingsPresets(ctx context.Context, mediaKind *string) (gen.MediaSettingsPresets, error) {
	body := gen.MediaSettingsPresets{Items: []gen.MediaSettingsPreset{}}
	query := app.store.Catalog.MediaSettingsPreset.Query()
	if mediaKind != nil {
		query.Where(mediasettingspreset.KindEQ(mediasettingspreset.Kind(*mediaKind)))
	}
	rows, err := query.Order(ent.Asc(mediasettingspreset.FieldKind, mediasettingspreset.FieldName)).All(ctx)
	if err != nil {
		return body, err
	}
	for _, r := range rows {
		body.Items = append(body.Items, gen.MediaSettingsPreset{
			Id: r.ID, MediaKind: string(r.Kind), Name: r.Name, Origin: gen.MediaSettingsPresetOrigin(r.Origin),
			EntityId: r.PcdEntityID, Version: r.Version,
			PropersRepacks: presetText(r.PropersRepacks), EnableMediaInfo: r.EnableMediaInfo,
		})
	}
	return body, nil
}

func (app *App) ListQualitySizePresets(ctx context.Context, mediaKind *string) (gen.QualitySizePresets, error) {
	body := gen.QualitySizePresets{Items: []gen.QualitySizePreset{}}
	query := app.store.Catalog.QualitySizePreset.Query()
	if mediaKind != nil {
		query.Where(qualitysizepreset.KindEQ(qualitysizepreset.Kind(*mediaKind)))
	}
	rows, err := query.Order(ent.Asc(qualitysizepreset.FieldKind, qualitysizepreset.FieldName)).All(ctx)
	if err != nil {
		return body, err
	}
	for _, r := range rows {
		item := gen.QualitySizePreset{
			Id: r.ID, MediaKind: string(r.Kind), Name: r.Name, Origin: gen.QualitySizePresetOrigin(r.Origin),
			EntityId: r.PcdEntityID, Version: r.Version, Qualities: []gen.QualitySizeLimits{},
		}
		for _, q := range r.Rows {
			item.Qualities = append(item.Qualities, gen.QualitySizeLimits{Quality: q.Quality, Min: q.Min, Max: q.Max, Preferred: q.Preferred})
		}
		body.Items = append(body.Items, item)
	}
	return body, nil
}
