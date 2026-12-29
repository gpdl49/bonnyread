package contracttest

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
)

// RSS readers advertise a maximum of 100 results. The fixture contains 40
// ordinary movies, 25 standard episodes, 15 daily episodes, 10 season packs,
// 5 yearless movie rejections and 5 malformed (oversized) movie names.
const rssPageSize = 100

type rssItem struct {
	Kind   string
	Title  string
	Series string
	Date   string
}

type rssPageResult struct {
	Parsed, Rejected, Failed, Evidence int
}

var rssResult rssPageResult

func BenchmarkRSSPageParse(b *testing.B) {
	data, err := os.ReadFile("../../../../testdata/release-parser/rss-page.json")
	if err != nil {
		b.Fatal(err)
	}
	var page []rssItem
	if err := json.Unmarshal(data, &page); err != nil {
		b.Fatal(err)
	}
	if len(page) != rssPageSize {
		b.Fatalf("page has %d titles, want %d", len(page), rssPageSize)
	}

	var engine releaseparser.Engine = arr.Engine{}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		var result rssPageResult
		for _, item := range page {
			switch item.Kind {
			case "movie":
				release, err := engine.ParseMovie(item.Title)
				switch {
				case err != nil:
					result.Failed++
				case release.Rejected:
					result.Rejected++
				default:
					result.Parsed++
				}
				result.Evidence += release.Attributes.Resolution
			default:
				var matched bool
				switch item.Kind {
				case "episode":
					matched = engine.MatchTVSingleEpisode(item.Title, item.Series, 2, 3)
				case "daily":
					_, matched = engine.MatchTVDailyEpisode(item.Title, item.Series, item.Date)
				case "pack":
					coverage, _, ok := engine.MatchTVCoverage(item.Title, item.Series)
					matched = ok && coverage.FullSeason && coverage.Season == 2
				}
				if !matched {
					result.Failed++
					continue
				}
				release, err := engine.ParseTVRelease(item.Title)
				if err != nil {
					result.Failed++
					continue
				}
				result.Parsed++
				result.Evidence += release.Attributes.Resolution
			}
		}
		rssResult = result
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*rssPageSize), "ns/title")
	b.ReportMetric(float64(rssResult.Failed), "failures/page")
	if rssResult.Parsed != 90 || rssResult.Rejected != 5 || rssResult.Failed != 5 || rssResult.Evidence == 0 {
		b.Fatalf("unexpected RSS page results: %+v", rssResult)
	}
}
