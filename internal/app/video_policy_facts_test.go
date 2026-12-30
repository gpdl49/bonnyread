package app

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/customformat"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/facts"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/profiles"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestVideoPolicyFacts(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, cfg store.DatabaseConfig) {
		setup := indexerTestConfig(t)
		setup.Database = cfg
		app := openTestApp(t, setup)
		ctx := t.Context()
		db := app.store.Catalog
		now := time.Now().UTC()
		profileDelay := db.DelayProfile.Create().SetName("Video profile default").SetUsenetDelaySeconds(300).SaveX(ctx)
		slotDelay := db.DelayProfile.Create().SetName("Video slot delay").SetUsenetDelaySeconds(600).SaveX(ctx)
		titleDelay := db.DelayProfile.Create().SetName("Video title delay").SetUsenetDelaySeconds(900).
			SetBypassIfAboveScore(true).SetBypassMinScore(12).SaveX(ctx)
		compiled, problems, err := evaluate.Compile(arr.Engine{}, evaluate.Profile{
			Items: []evaluate.Item{{Name: "WEB", Qualities: []string{"WEBDL-1080p"}, Allowed: true}},
			Name:  "Video fixture", Cutoff: "WEB", UpgradeScoreIncrement: 1, Scores: map[string]int{"Announce": 12},
		}, []customformat.Format{{Name: "Announce", Conditions: []cond.Condition{
			{Type: cond.Uploader, Patterns: []string{"^Crew$"}},
			{Type: cond.FreeleechPercent, Min: new(float64(50))},
			{Type: cond.AnnounceType, Values: []string{"new"}},
			{Type: cond.Origin, Values: []string{"scene"}},
			{Type: cond.Category, Patterns: []string{"(?i)^video$"}},
			{Type: cond.TrackerTags, Patterns: []string{"(?i)^hdr$"}},
			{Type: cond.Seeders, Min: new(float64(7))},
			{Type: cond.Leechers, Max: new(float64(2))},
			{Type: cond.Indexer, Values: []string{"definition:synthetic", "tag:fixture"}},
			{Type: cond.Protocol, Values: []string{"usenet"}},
			{Type: cond.Age, Max: new(float64(2))},
			{Type: cond.Scene},
		}}}, nil)
		if err != nil || len(problems) > 0 {
			t.Fatalf("compile video fixture: %v, %v", err, problems)
		}
		for _, kind := range []struct {
			name, prefix, titleWord string
			media                   delayslot.MediaKind
			target                  evaluate.Target
		}{
			{"movie", "Lantern.Harbor.2024", "", delayslot.MediaKindMovie, evaluate.Target{MovieTitle: "Lantern Harbor", MovieYear: 2024, Monitored: true}},
			{"episode", "Lantern.Harbor.S01E01", ".The.French.Window", delayslot.MediaKindTv, evaluate.Target{Monitored: true, Episode: &evaluate.EpisodeTarget{SeriesTitle: "Lantern Harbor", Season: 1, Episode: 1, Title: "The French Window"}}},
			{"pack", "Lantern.Harbor.S01", ".The.French.Window", delayslot.MediaKindTv, evaluate.Target{Season: &evaluate.SeasonTarget{SeriesTitle: "Lantern Harbor", Season: 1, Episodes: []evaluate.SeasonEpisode{{Title: "The French Window", Episode: 1, Aired: true, Monitored: true}}}}},
		} {
			t.Run(kind.name, func(t *testing.T) {
				slot := "fixture-" + kind.name
				profile := &ent.QualityProfile{DelayProfileID: &profileDelay.ID}
				placement := &ent.TitleSlot{}
				resolve := func(want time.Duration) *evaluate.DelayPolicy {
					t.Helper()
					resolved, err := profiles.ResolveDelay(ctx, db, kind.media, slot, placement, profile)
					if err != nil || resolved == nil || resolved.UsenetDelay != want {
						t.Fatalf("delay = %+v, %v, want %v", resolved, err, want)
					}
					return resolved
				}
				resolve(5 * time.Minute)
				db.DelaySlot.Create().SetMediaKind(kind.media).SetSlot(slot).SetDelayProfileID(slotDelay.ID).ExecX(ctx)
				resolve(10 * time.Minute)
				placement.DelayProfileOverrideID = &titleDelay.ID
				policy := resolve(15 * time.Minute)

				// Cases derived from Sonarr AggregateLanguages. All release and
				// episode names here are invented for this test.
				for _, tc := range []struct {
					name, suffix, declared string
					want                   []string
					announce               bool
				}{
					{"unknown or episode title only", "", "", []string{"ja"}, true},
					{"declaration wins", ".FRENCH", "deu", []string{"de"}, true},
					{"language repeated outside episode title", ".FRENCH", "", []string{"fr"}, true},
					{"multi expands", ".MULTI", "", []string{"en", "it"}, true},
					{"missing announce fact", "", "", []string{"ja"}, false},
				} {
					t.Run(tc.name, func(t *testing.T) {
						for _, route := range []string{"search", "rss", "announce", "manual", "import"} {
							target := kind.target
							target.Item = facts.Item{OriginalLanguage: "jpn"}
							release := acquisition.Release{Title: kind.prefix + kind.titleWord + tc.suffix + ".1080p.WEB-DL.H264-Crew",
								PublishedAt: now.Add(-time.Minute), Attributes: map[string]string{
									"releaseorigin": "SCENE", "category": "Video", "trackertags": "HDR", "announcetype": "new",
									"downloadvolumefactor": "0.5", "seeders": "7", "leechers": "2", "language": tc.declared,
								}}
							if tc.announce {
								release.Attributes["uploader"] = "Crew"
							}
							indexer := &ent.Indexer{ID: "fixture", DefinitionID: "synthetic", Settings: map[string]string{"multi_languages": "en,ita"}}
							if route == "manual" {
								// Exercise the same allowlist used for stored
								// search results, including a JSON round trip.
								meta := evaluation.ReleaseMetadata(release)
								raw, err := json.Marshal(meta)
								if err != nil {
									t.Fatal(err)
								}
								var saved model.ReleaseMetadata
								if err := json.Unmarshal(raw, &saved); err != nil {
									t.Fatal(err)
								}
								release.Attributes, release.PublishedAt = saved.Attributes, saved.PublishedAt
							}
							input := evaluation.EvaluateRelease("fixture", indexer.ID, managed.WithEvaluationIndexer(release, indexer))
							options := evaluate.Options{Mode: evaluate.RSS, Now: now}
							if route == "search" || route == "manual" || route == "import" {
								options.Mode = evaluate.Interactive
							}
							got := compiled.Evaluate(ctx, input, target, options)
							wantScore := 0
							if tc.announce {
								wantScore = 12
							}
							if got.Verdict != evaluate.Accept || got.Score != wantScore || !slices.Equal(got.Languages, tc.want) {
								t.Fatalf("%s %s: verdict=%s score=%d languages=%v findings=%v", kind.name, route, got.Verdict, got.Score, got.Languages, got.Findings)
							}
							if route == "import" {
								holder := evaluate.NewIncumbent(arr.Engine{}, string(kind.media), evaluate.File, "fixture", "Renamed.mkv", now, facts.Item{})
								importing.ApplyDownloadEvidence(&holder, &ent.Download{ReleaseMetadata: evaluation.ReleaseMetadata(release, got)}, now)
								if !slices.Equal(holder.Facts.Languages.Value, tc.want) || holder.Facts.OriginalLanguage.Value != "ja" {
									t.Fatalf("import evidence = %+v, %+v", holder.Facts.Languages, holder.Facts.OriginalLanguage)
								}
							}
							got = compiled.Timing(got, input, target, policy, release.PublishedAt, options)
							wantVerdict := evaluate.Accept
							if options.Mode != evaluate.Interactive && !tc.announce {
								wantVerdict = evaluate.Deferred
							}
							if got.Verdict != wantVerdict {
								t.Fatalf("%s: timing = %s, want %s", route, got.Verdict, wantVerdict)
							}
						}
					})
				}
			})
		}
	})
}
