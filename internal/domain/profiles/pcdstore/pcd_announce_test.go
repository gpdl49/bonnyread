package pcdstore

import (
	"slices"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformat"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformatcondition"
)

// Announce-metadata conditions materialise into payloads the engine compiles
// (PRF-069); an indexer scope it cannot evaluate never matches (PRF-070).
func TestPcdMaterialiseAnnounceConditions(t *testing.T) {
	eachEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		s := openTestStore(t, ctx, t.TempDir(), config)
		db, err := s.LinkPcdDatabase(ctx, PcdLinkSpec{Name: "Synthetic", ShortName: "syn", RepoURL: "https://example.test/db"})
		pcdCheck(t, err)
		condition := func(typ, params string) string {
			return `{"type":"` + typ + `","domain":"*","negate":false,"required":false` + params + `}`
		}
		regex := refDoc(t, merge.AggregateRegex, "Crew", map[string]string{"pattern": `"^crew$"`})
		format := refDoc(t, merge.AggregateCustomFormat, "Announce", map[string]string{
			"include_in_rename":             "false",
			"conditions[uploader]":          condition("uploader", `,"regex":{regex:Crew}`),
			"conditions[freeleech_percent]": condition("freeleech_percent", `,"min":50,"max":100`),
			"conditions[seeders]":           condition("seeders", `,"min":5`),
			"conditions[leechers]":          condition("leechers", `,"max":9`),
			"conditions[age]":               condition("age", `,"max":60`),
			"conditions[announce_type]":     condition("announce_type", `,"values":["new","promo"]`),
			"conditions[origin]":            condition("origin", `,"values":["p2p"]`),
			"conditions[protocol]":          condition("protocol", `,"values":["torrent"]`),
			"conditions[indexer]":           condition("indexer", `,"values":["tag:private"]`),
			"conditions[category]":          condition("category", `,"values":["Movies/HD (x264)"]`),
			"conditions[tracker_tags]":      condition("tracker_tags", `,"values":["sci.fi"]`),
			"conditions[scene]":             condition("scene", ""),
		})
		unusable := refDoc(t, merge.AggregateCustomFormat, "Unusable", map[string]string{
			"include_in_rename":      "false",
			"conditions[definition]": `{"type":"indexer","domain":"*","negate":true,"required":true,"values":["definition:example","tag:private"]}`,
			"conditions[no bounds]":  condition("seeders", ""),
			"conditions[reversed]":   condition("age", `,"min":2,"max":1`),
			"conditions[bad origin]": condition("origin", `,"values":["web"]`),
			"conditions[no regex]":   condition("uploader", ""),
		})
		applyPull(t, s, db, "c1", nil, regex, format, unusable)

		load := func(name string) map[string]cond.Condition {
			row := s.Catalog.CustomFormat.Query().Where(customformat.Name("syn/" + name)).OnlyX(ctx)
			out := map[string]cond.Condition{}
			for _, c := range s.Catalog.CustomFormatCondition.Query().Where(customformatcondition.CustomFormatID(row.ID)).
				Order(ent.Asc(customformatcondition.FieldPosition)).AllX(ctx) {
				out[c.Name] = cond.Condition{Name: c.Name, Type: cond.Type(c.Type), Negate: c.Negate, Required: c.Required,
					Patterns: c.Payload.Patterns, Values: c.Payload.Values, Min: c.Payload.Min, Max: c.Payload.Max}
			}
			return out
		}
		facts := cond.Facts{Title: "Release", Uploader: cond.Is("Crew"), Seeders: cond.Is(5), Leechers: cond.Is(9),
			Age: cond.Is(time.Minute), AnnounceType: cond.Is("PROMO"), Origin: cond.Is("P2P"), Protocol: cond.Is("torrent"),
			IndexerID: cond.Is("ix"), IndexerTags: cond.Is([]string{"Private"}), Category: cond.Is("movies/hd (x264)"),
			TrackerTags: cond.Is([]string{"drama", "Sci.Fi"}), IndexerFlags: cond.Is(cond.IndexerFlags{Set: []string{"scene"}, DownloadFactor: 0.5, UploadFactor: 1})}
		matches := func(c cond.Condition) cond.Outcome {
			set, err := cond.Compile([]cond.Condition{c}, nil)
			pcdCheck(t, err)
			return set.Evaluate(ctx, cond.NewInput(&facts), false).Outcome
		}
		conditions := load("Announce")
		if len(conditions) != 12 {
			t.Fatalf("conditions = %v", conditions)
		}
		for name, c := range conditions {
			if string(c.Type) != name || matches(c) != cond.Pass {
				t.Errorf("%s = %+v: %s", name, c, matches(c))
			}
		}
		// Free text matches whole values only, with no pattern syntax.
		facts.TrackerTags = cond.Is([]string{"sciXfi", "sci.fiction"})
		if matches(conditions["tracker_tags"]) != cond.Fail {
			t.Error("tracker_tags matched part of a value")
		}

		facts.IndexerTags = cond.Is([]string{"private"})
		for name, c := range load("Unusable") {
			if c.Negate || matches(c) == cond.Pass {
				t.Errorf("%s = %+v", name, c)
			}
		}
		var codes []string
		for _, e := range s.Catalog.PcdEntity.Query().AllX(ctx) {
			for _, p := range e.Problems {
				codes = append(codes, p.Code+" "+p.Path)
			}
		}
		slices.Sort(codes)
		if want := []string{
			"materialise_condition_unusable conditions[bad origin]",
			"materialise_condition_unusable conditions[no bounds]",
			"materialise_condition_unusable conditions[no regex]",
			"materialise_condition_unusable conditions[reversed]",
			"materialise_indexer_not_portable conditions[definition]",
		}; !slices.Equal(codes, want) {
			t.Fatalf("problems = %v", codes)
		}
	})
}
