package tv

import (
	"context"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
)

// maxSearchAliases bounds the extra title queries one TV search sends.
const maxSearchAliases = 3

// SceneTitles returns a series' approved alternate titles for one season:
// scene mappings, XEM names, folded titles and user titles, unscoped or scoped to the
// season (DOM-018, MET-030). parse holds the titles releases may be matched
// by (usage parse or all); search the titles searched in addition to the
// series title (usage search or all). Metadata aliases are left out: they are
// not approved for matching.
func SceneTitles(ctx context.Context, catalog *ent.Client, seriesID int64, season int) (parse, search []string, err error) {
	rows, err := catalog.AltTitle.Query().Where(alttitle.EntityIDEQ(seriesID),
		alttitle.SourceIn(alttitle.SourceSceneMapping, alttitle.SourceXem, alttitle.SourceUser, alttitle.SourceMerged),
		alttitle.Or(alttitle.SeasonScopeIsNil(), alttitle.SeasonScopeEQ(season))).
		Order(ent.Asc(alttitle.FieldID)).All(ctx)
	if err != nil {
		return nil, nil, err
	}
	add := func(list []string, title string) []string {
		if slices.ContainsFunc(list, func(t string) bool { return strings.EqualFold(t, title) }) {
			return list
		}
		return append(list, title)
	}
	for _, row := range rows {
		switch row.Usage {
		case alttitle.UsageParse:
			parse = add(parse, row.Title)
		case alttitle.UsageSearch:
			search = add(search, row.Title)
		case alttitle.UsageAll:
			parse, search = add(parse, row.Title), add(search, row.Title)
		}
	}
	return parse, search, nil
}
