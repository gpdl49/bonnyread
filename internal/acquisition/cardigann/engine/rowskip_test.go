package engine

import (
	"net/url"
	"testing"
	"time"
)

const rowSkipDefinition = `id: rowskip
name: Row Skip
type: public
links:
  - https://rows.invalid/
caps:
  categorymappings:
    - {id: 1, cat: Movies}
  modes:
    search: [q]
search:
  paths:
    - path: browse
  rows:
    selector: tr
  fields:
    title:
      selector: a.name
    download:
      selector: a.name
      attribute: href
    details:
      selector: a.details
      attribute: href
    seeders:
      selector: td.seeds
    leechers:
      selector: td.leeches
`

func runtimeReleases(t *testing.T, definition, body string) ([]string, map[string][2]string, error) {
	t.Helper()
	def, err := Parse("rowskip.yml", []byte(definition))
	if err != nil {
		t.Fatal(err)
	}
	base, _ := url.Parse("https://rows.invalid/")
	reqs, err := def.SearchRequests(base, url.Values{"t": {"search"}, "q": {"x"}}, def.Config(base, nil), testNow)
	if err != nil || len(reqs) != 1 {
		t.Fatalf("requests %v %v", reqs, err)
	}
	releases, err := def.Releases(reqs[0], "https://rows.invalid/browse", []byte(body), time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC))
	var titles []string
	peers := map[string][2]string{}
	for _, r := range releases {
		titles = append(titles, r.Title)
		peers[r.Title] = [2]string{r.Attributes["seeders"], r.Attributes["leechers"]}
	}
	return titles, peers, err
}

// Seeders and leechers follow ParseUtil.CoerceInt and CoerceLong: only
// digits, dots and commas count, and 5,000,000 or more reads as zero.
func TestPeerCountsCoerce(t *testing.T) {
	body := `<table>
<tr><td><a class="name" href="/t/1">one</a><a class="details" href="/d/1">d</a></td>
  <td class="seeds">19
     +780 ext</td><td class="leeches">1,234</td></tr>
<tr><td><a class="name" href="/t/2">two</a><a class="details" href="/d/2">d</a></td>
  <td class="seeds">5000000</td><td class="leeches">-</td></tr>
</table>`
	titles, peers, err := runtimeReleases(t, rowSkipDefinition, body)
	if err != nil || len(titles) != 2 {
		t.Fatalf("releases %v %v", titles, err)
	}
	if peers["one"] != [2]string{"19780", "1234"} {
		t.Errorf("one: %v", peers["one"])
	}
	// "-" keeps no digit, which NormalizeNumber reads as "0".
	if peers["two"] != [2]string{"0", "0"} {
		t.Errorf("two seeders: %v", peers["two"])
	}
}

// An HTML row whose release cannot be built is skipped, as Cardigann's
// per-row catch does, and the other rows are still returned.
func TestBadHTMLRowSkipped(t *testing.T) {
	body := `<table>
<tr><td><a class="name" href="/t/1">good</a><a class="details" href="/d/1">d</a></td><td class="seeds">3</td><td class="leeches">1</td></tr>
<tr><td><a class="name" href="javascript:void(0)">no link</a><a class="details" href="/d/2">d</a></td><td class="seeds">3</td><td class="leeches">1</td></tr>
<tr><td><a class="name" href="/t/3">no details</a><a class="details" href="mailto:x">d</a></td><td class="seeds">3</td><td class="leeches">1</td></tr>
<tr><td><a class="name" href="/t/4">overflow</a><a class="details" href="/d/4">d</a></td><td class="seeds">99999999999</td><td class="leeches">1</td></tr>
<tr><td><a class="name" href="/t/5">also good</a><a class="details" href="/d/5">d</a></td><td class="seeds">0</td><td class="leeches">0</td></tr>
</table>`
	titles, _, err := runtimeReleases(t, rowSkipDefinition, body)
	if err != nil || len(titles) != 2 || titles[0] != "good" || titles[1] != "also good" {
		t.Fatalf("releases %q %v", titles, err)
	}
}
