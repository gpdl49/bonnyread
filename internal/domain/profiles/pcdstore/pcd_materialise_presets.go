package pcdstore

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdcodec"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettingspreset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingpreset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualitysizepreset"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Presets materialise one row per live entity (07-profiles §3.16). An entity
// name is movie/<name> or tv/<name> (pcdcodec.PresetName); the row name is
// <short name>/<name> and is unique within its media kind. Nothing binds a
// preset row, so the row of a removed entity is always deleted.

// presetRow is what the three preset tables share.
type presetRow struct {
	id     int64
	entity int64
	name   string
	origin string
}

// presetTable adapts one preset table to reconcilePresets. same compares the
// typed fields only.
type presetTable struct {
	rows   []presetRow
	same   func(id int64, e *pcdEffective) bool
	create func(e *pcdEffective, kind, name string) error
	update func(id int64, e *pcdEffective, name string) error
	remove func(id int64) error
	taken  func(kind, name string, not int64) (bool, error)
}

func (m *materialiser) reconcilePresets(kind pcdentity.Kind, table presetTable) error {
	existing := map[int64]presetRow{}
	for _, row := range table.rows {
		existing[row.entity] = row
	}
	entities := m.of(kind)
	wanted := map[int64]bool{}
	for _, e := range entities {
		if _, _, ok := pcdcodec.SplitPresetName(e.presetName()); ok {
			wanted[e.row.ID] = true
		}
	}
	// Stale rows go first, so that their names are free.
	for _, row := range table.rows {
		if !wanted[row.entity] {
			if err := table.remove(row.id); err != nil {
				return err
			}
			m.changed = true
		}
	}
	for _, e := range entities {
		mediaKind, short, ok := pcdcodec.SplitPresetName(e.presetName())
		if !ok {
			e.problem("preset_invalid", "name", "a preset name is movie/<name> or tv/<name>, so this one is not in effect")
			continue
		}
		name := m.database.ShortName + "/" + short
		row, found := existing[e.row.ID]
		if found && row.name == name && row.origin == origin(e) && table.same(row.id, e) {
			continue
		}
		if !found || row.name != name {
			taken, err := table.taken(mediaKind, name, row.id)
			if err != nil {
				return err
			}
			if taken {
				if !found {
					e.problem("name_taken", "name", "another %s preset is named %q, so this one is not in effect", mediaKind, name)
					continue
				}
				e.problem("name_taken", "name", "another %s preset is named %q; the previous name stays", mediaKind, name)
				name = row.name
			}
		}
		var err error
		if found {
			err = table.update(row.id, e, name)
		} else {
			err = table.create(e, mediaKind, name)
		}
		if err != nil {
			return err
		}
		m.changed = true
	}
	return nil
}

func (e *pcdEffective) presetName() string {
	if name := e.str("name"); name != "" {
		return name
	}
	return e.row.Name
}

func (m *materialiser) presets(ctx context.Context) error {
	if err := m.namingPresets(ctx); err != nil {
		return err
	}
	if err := m.mediaSettingsPresets(ctx); err != nil {
		return err
	}
	return m.qualitySizePresets(ctx)
}

type namingValues struct {
	rename, replace                             bool
	colon, custom, movie, folder                string
	standard, daily, anime, series, season, mul string
}

func namingOf(e *pcdEffective) namingValues {
	return namingValues{e.flag("rename"), e.flag("replace_illegal_characters"),
		e.str("colon_replacement_format"), e.str("custom_colon_replacement_format"), e.str("movie_format"), e.str("movie_folder_format"),
		e.str("standard_episode_format"), e.str("daily_episode_format"), e.str("anime_episode_format"),
		e.str("series_folder_format"), e.str("season_folder_format"), e.str("multi_episode_style")}
}

func (m *materialiser) namingPresets(ctx context.Context) error {
	client := m.tx.Catalog.NamingPreset
	rows, err := client.Query().Where(namingpreset.PcdEntityIDIn(m.entityIDs...)).All(ctx)
	if err != nil {
		return err
	}
	byID := map[int64]*ent.NamingPreset{}
	table := presetTable{}
	for _, r := range rows {
		byID[r.ID] = r
		table.rows = append(table.rows, presetRow{r.ID, r.PcdEntityID, r.Name, string(r.Origin)})
	}
	table.same = func(id int64, e *pcdEffective) bool {
		r := byID[id]
		return namingOf(e) == namingValues{r.Rename, r.ReplaceIllegalCharacters, r.ColonReplacementFormat, r.CustomColonReplacementFormat,
			r.MovieFormat, r.MovieFolderFormat, r.StandardEpisodeFormat, r.DailyEpisodeFormat, r.AnimeEpisodeFormat,
			r.SeriesFolderFormat, r.SeasonFolderFormat, r.MultiEpisodeStyle}
	}
	table.create = func(e *pcdEffective, kind, name string) error {
		v := namingOf(e)
		return client.Create().SetKind(namingpreset.Kind(kind)).SetName(name).SetOrigin(namingpreset.Origin(origin(e))).SetPcdEntityID(e.row.ID).
			SetRename(v.rename).SetReplaceIllegalCharacters(v.replace).SetColonReplacementFormat(v.colon).
			SetCustomColonReplacementFormat(v.custom).SetMovieFormat(v.movie).SetMovieFolderFormat(v.folder).
			SetStandardEpisodeFormat(v.standard).SetDailyEpisodeFormat(v.daily).SetAnimeEpisodeFormat(v.anime).
			SetSeriesFolderFormat(v.series).SetSeasonFolderFormat(v.season).SetMultiEpisodeStyle(v.mul).Exec(ctx)
	}
	table.update = func(id int64, e *pcdEffective, name string) error {
		v := namingOf(e)
		return client.UpdateOneID(id).SetName(name).SetOrigin(namingpreset.Origin(origin(e))).
			SetRename(v.rename).SetReplaceIllegalCharacters(v.replace).SetColonReplacementFormat(v.colon).
			SetCustomColonReplacementFormat(v.custom).SetMovieFormat(v.movie).SetMovieFolderFormat(v.folder).
			SetStandardEpisodeFormat(v.standard).SetDailyEpisodeFormat(v.daily).SetAnimeEpisodeFormat(v.anime).
			SetSeriesFolderFormat(v.series).SetSeasonFolderFormat(v.season).SetMultiEpisodeStyle(v.mul).AddVersion(1).Exec(ctx)
	}
	table.remove = func(id int64) error { return client.DeleteOneID(id).Exec(ctx) }
	table.taken = func(kind, name string, not int64) (bool, error) {
		return client.Query().Where(namingpreset.KindEQ(namingpreset.Kind(kind)), namingpreset.Name(name), namingpreset.IDNEQ(not)).Exist(ctx)
	}
	return m.reconcilePresets(pcdentity.KindNaming, table)
}

func (m *materialiser) mediaSettingsPresets(ctx context.Context) error {
	client := m.tx.Catalog.MediaSettingsPreset
	rows, err := client.Query().Where(mediasettingspreset.PcdEntityIDIn(m.entityIDs...)).All(ctx)
	if err != nil {
		return err
	}
	byID := map[int64]*ent.MediaSettingsPreset{}
	table := presetTable{}
	for _, r := range rows {
		byID[r.ID] = r
		table.rows = append(table.rows, presetRow{r.ID, r.PcdEntityID, r.Name, string(r.Origin)})
	}
	table.same = func(id int64, e *pcdEffective) bool {
		return byID[id].PropersRepacks == e.str("propers_repacks") && byID[id].EnableMediaInfo == e.flag("enable_media_info")
	}
	table.create = func(e *pcdEffective, kind, name string) error {
		return client.Create().SetKind(mediasettingspreset.Kind(kind)).SetName(name).SetOrigin(mediasettingspreset.Origin(origin(e))).
			SetPcdEntityID(e.row.ID).SetPropersRepacks(e.str("propers_repacks")).SetEnableMediaInfo(e.flag("enable_media_info")).Exec(ctx)
	}
	table.update = func(id int64, e *pcdEffective, name string) error {
		return client.UpdateOneID(id).SetName(name).SetOrigin(mediasettingspreset.Origin(origin(e))).
			SetPropersRepacks(e.str("propers_repacks")).SetEnableMediaInfo(e.flag("enable_media_info")).AddVersion(1).Exec(ctx)
	}
	table.remove = func(id int64) error { return client.DeleteOneID(id).Exec(ctx) }
	table.taken = func(kind, name string, not int64) (bool, error) {
		return client.Query().Where(mediasettingspreset.KindEQ(mediasettingspreset.Kind(kind)), mediasettingspreset.Name(name),
			mediasettingspreset.IDNEQ(not)).Exist(ctx)
	}
	return m.reconcilePresets(pcdentity.KindMediaSettings, table)
}

// qualitySizes lists the rows of a quality-size preset by quality. Unknown
// and kindless qualities are inert (PRF-025).
func qualitySizes(e *pcdEffective) []model.QualitySize {
	out := []model.QualitySize{}
	for _, quality := range e.keyed("rows") {
		if !pcdcodec.Quality(quality) {
			continue
		}
		raw, _ := e.get("rows[" + quality + "]")
		row, _ := raw.(map[string]any)
		lo, _ := row["min"].(float64)
		hi, _ := row["max"].(float64)
		preferred, _ := row["preferred"].(float64)
		out = append(out, model.QualitySize{Quality: quality, Min: lo, Max: hi, Preferred: preferred})
	}
	return out
}

func (m *materialiser) qualitySizePresets(ctx context.Context) error {
	client := m.tx.Catalog.QualitySizePreset
	rows, err := client.Query().Where(qualitysizepreset.PcdEntityIDIn(m.entityIDs...)).All(ctx)
	if err != nil {
		return err
	}
	byID := map[int64]*ent.QualitySizePreset{}
	table := presetTable{}
	for _, r := range rows {
		byID[r.ID] = r
		table.rows = append(table.rows, presetRow{r.ID, r.PcdEntityID, r.Name, string(r.Origin)})
	}
	table.same = func(id int64, e *pcdEffective) bool {
		a, _ := json.Marshal(byID[id].Rows)
		b, _ := json.Marshal(qualitySizes(e))
		return slices.Equal(a, b)
	}
	table.create = func(e *pcdEffective, kind, name string) error {
		return client.Create().SetKind(qualitysizepreset.Kind(kind)).SetName(name).SetOrigin(qualitysizepreset.Origin(origin(e))).
			SetPcdEntityID(e.row.ID).SetRows(qualitySizes(e)).Exec(ctx)
	}
	table.update = func(id int64, e *pcdEffective, name string) error {
		return client.UpdateOneID(id).SetName(name).SetOrigin(qualitysizepreset.Origin(origin(e))).
			SetRows(qualitySizes(e)).AddVersion(1).Exec(ctx)
	}
	table.remove = func(id int64) error { return client.DeleteOneID(id).Exec(ctx) }
	table.taken = func(kind, name string, not int64) (bool, error) {
		return client.Query().Where(qualitysizepreset.KindEQ(qualitysizepreset.Kind(kind)), qualitysizepreset.Name(name),
			qualitysizepreset.IDNEQ(not)).Exist(ctx)
	}
	return m.reconcilePresets(pcdentity.KindQualitySize, table)
}
