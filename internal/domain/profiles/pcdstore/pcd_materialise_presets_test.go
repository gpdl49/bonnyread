package pcdstore

import (
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingpreset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualitysizepreset"
)

func TestPcdMaterialisePresets(t *testing.T) {
	eachEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		s := openTestStore(t, ctx, t.TempDir(), config)
		db, err := s.LinkPcdDatabase(ctx, PcdLinkSpec{Name: "Synthetic", ShortName: "syn", RepoURL: "https://example.test/db"})
		pcdCheck(t, err)
		naming := func(format string) PcdPullDoc {
			return refDoc(t, merge.AggregateNaming, "movie/Default", map[string]string{"rename": "true",
				"replace_illegal_characters": "true", "colon_replacement_format": `"dash"`, "movie_format": `"` + format + `"`,
				"movie_folder_format": `"folder"`})
		}
		tvNaming := refDoc(t, merge.AggregateNaming, "tv/Default", map[string]string{"rename": "false",
			"replace_illegal_characters": "false", "colon_replacement_format": `"custom"`, "custom_colon_replacement_format": `" ~ "`,
			"standard_episode_format": `"std"`, "daily_episode_format": `"daily"`, "anime_episode_format": `"anime"`,
			"series_folder_format": `"title"`, "season_folder_format": `"season"`, "multi_episode_style": `"range"`})
		media := refDoc(t, merge.AggregateMediaSettings, "movie/Default",
			map[string]string{"propers_repacks": `"PreferAndUpgrade"`, "enable_media_info": "true"})
		sizes := refDoc(t, merge.AggregateQualitySize, "tv/Default", map[string]string{
			"rows[WEBDL-1080p]": `{"min":2.5,"max":130,"preferred":95}`,
			"rows[HDTV-480p]":   `{"min":1,"max":2,"preferred":1}`,
		})
		invalid := refDoc(t, merge.AggregateNaming, "Unkinded", nil)
		before := profilesChanged(t, s)
		applyPull(t, s, db, "c1", nil, naming("one"), tvNaming, media, sizes, invalid)
		if got := profilesChanged(t, s); got != before+1 {
			t.Fatalf("profiles.changed events = %d, want %d", got, before+1)
		}

		movie := s.Catalog.NamingPreset.Query().Where(namingpreset.KindEQ(namingpreset.KindMovie)).OnlyX(ctx)
		if movie.Name != "syn/Default" || !movie.Rename || !movie.ReplaceIllegalCharacters || movie.ColonReplacementFormat != "dash" ||
			movie.MovieFormat != "one" || movie.MovieFolderFormat != "folder" || movie.StandardEpisodeFormat != "" ||
			movie.Origin != namingpreset.OriginUpstream {
			t.Fatalf("movie naming = %+v", movie)
		}
		series := s.Catalog.NamingPreset.Query().Where(namingpreset.KindEQ(namingpreset.KindTv)).OnlyX(ctx)
		if series.Name != "syn/Default" || series.CustomColonReplacementFormat != " ~ " || series.MultiEpisodeStyle != "range" ||
			series.SeriesFolderFormat != "title" || series.MovieFormat != "" {
			t.Fatalf("tv naming = %+v", series)
		}
		if row := s.Catalog.MediaSettingsPreset.Query().OnlyX(ctx); row.PropersRepacks != "PreferAndUpgrade" || !row.EnableMediaInfo {
			t.Fatalf("media settings = %+v", row)
		}
		// The kindless HDTV-480p is inert.
		size := s.Catalog.QualitySizePreset.Query().OnlyX(ctx)
		if size.Kind != qualitysizepreset.KindTv || len(size.Rows) != 1 || size.Rows[0].Quality != "WEBDL-1080p" ||
			size.Rows[0].Min != 2.5 || size.Rows[0].Max != 130 || size.Rows[0].Preferred != 95 {
			t.Fatalf("quality size = %+v", size)
		}

		// PRF-045: an unchanged state writes nothing.
		pcdCheck(t, s.Transact(ctx, func(tx *store.Tx) error {
			out, err := s.MaterialisePcd(ctx, tx, db)
			if err == nil && out.Changed {
				t.Error("unchanged state rematerialised")
			}
			return err
		}))

		// A changed field updates its row; a removed entity loses its row.
		applyPull(t, s, db, "c2", nil, naming("two"), media, invalid)
		got := s.Catalog.NamingPreset.Query().OnlyX(ctx)
		if got.ID != movie.ID || got.MovieFormat != "two" || got.Version != movie.Version+1 {
			t.Fatalf("updated naming = %+v", got)
		}
		if s.Catalog.QualitySizePreset.Query().CountX(ctx) != 0 {
			t.Fatal("removed quality-size preset kept")
		}

		// Unlinking removes the preset rows with the database.
		_, err = s.UnlinkPcdDatabase(ctx, db, false)
		pcdCheck(t, err)
		if n := s.Catalog.NamingPreset.Query().CountX(ctx) + s.Catalog.MediaSettingsPreset.Query().CountX(ctx); n != 0 {
			t.Fatalf("%d preset rows after unlink", n)
		}
	})
}
