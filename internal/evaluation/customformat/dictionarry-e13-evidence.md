# E1.3 Dictionarry disagreement evidence

The E1.3 lane at Bonnyread base `b7a45402fd401fb882f2c25ddbab1ebaa77ad914`
compiled all 659 v2 and 487 v1 expressions, all 259 v2 formats for each of
movie and TV, and all 255 v1 formats for movie. The v2 database has zero
custom-format test rows. The v1 lane passed 366 of 400 pattern cases and
40 of 45 current custom-format cases. It excluded 241 v1 custom-format
cases whose recorded condition names or types are absent from their
current formats. The remaining 39 IDs appear in
[`scripts/dictionarry-pending.json`](../../../scripts/dictionarry-pending.json).

| Input | Pin |
| --- | --- |
| Dictionarry v1 database | [`5ba1f9f163fc9b2aacefe14636f07106802a52d4`](https://github.com/Dictionarry-Hub/database/tree/5ba1f9f163fc9b2aacefe14636f07106802a52d4) |
| Dictionarry v2 database | [`5be5a53a405c03e570f36b6c5b6a346b6a97ea57`](https://github.com/Dictionarry-Hub/database/tree/5be5a53a405c03e570f36b6c5b6a346b6a97ea57) |
| Dictionarry schema | [`e1c2bd73d7003f254ad135eeefbbed7b47f095b1`](https://github.com/Dictionarry-Hub/schema/tree/e1c2bd73d7003f254ad135eeefbbed7b47f095b1) |

## Pattern cases for database maintainers

Compile the pattern from the v1 YAML record directly with regexp2
v1.11.5 in default mode with `IgnoreCase`. Evaluate each test input in the
same record and compare the match boolean with the test expectation.
This bypasses Bonnyread's normalizer and prefilter and reproduces all
34 disagreements below. The production lane also found zero differences
across 786,156 filtered and unfiltered comparisons and zero timeouts.
The IDs below are the YAML test IDs within each named pattern.

| Pattern and IDs | Observation and suggested upstream review |
| --- | --- |
| ASL 3, 4; DS4K 3, 4; HDTV 3, 4 | ASL, DS4K, HDTV and h265 have identical ordered input and expectation pairs. Review which positives each pattern should own. |
| BBC iPlayer 1, 2, 4; Dropout TV 1, 2, 4 | BBC iPlayer, Dropout TV and Apple TV+ have identical ordered input and expectation pairs. Use positive inputs for the service each pattern names. |
| AVC 1–5 | AVC and HEVC have identical ordered input and expectation pairs. Review AVC's corpus separately from HEVC's. ID 4 also agrees when compiled in case-sensitive mode. |
| HDR10 (Missing Groups) 1, 3; HDR10 (Negation) 1–3 | Both suites have identical ordered input and expectation pairs. Review the group membership assumptions and whether the negation expectation belongs on a format condition. |
| Max Rename 1, 5; iTunes Rename 2–4 | Each rename suite shares its ordinary service suite's inputs and expectations. The affected inputs omit the adjacent bracket required by the rename pattern. Add examples with the intended bracket syntax. |
| B&W 1 | The affected input places the colour marker before the year. Check whether the year-before-marker requirement or the case should change. |
| x264 3–5 | The pattern's DVDRip alternative accepts the affected inputs. Check whether that alternative should satisfy a standalone x264 test. |
| Repack1 2; Roku 2, 3 | These cases agree when compiled case-sensitively. Clarify the intended flags for upstream tests. Bonnyread uses IgnoreCase under PRF-099. |

## Custom-format cases for database maintainers

Run each v1 case through the full condition set and inspect its
condition groups. The two release-group regex conditions alone agree
with the original expectation in each case. The saved
condition results cover the two regex conditions. In the full evaluation
the required resolution is the only failing group, so each format is
rejected under EVL-039.

| Format and YAML test ID | Required resolution | Resolution parsed by Bonnyread |
| --- | --- | --- |
| 2160p Balanced Tier 3 / 1 | 2160p | 1080p |
| 2160p Balanced Tier 3 / 3 | 2160p | 720p |
| 720p Balanced Tier 1 / 1 | 720p | 1080p |
| 720p Balanced Tier 1 / 2 | 720p | 2160p |
| 720p Balanced Tier 1 / 4 | 720p | 2160p |

Update the fixtures to use the format's required resolution or expect a
non-match when asserting full-format behaviour. The v1 evaluation uses the
movie parser because those YAML rows carry no movie or series discriminator.
The historical DVD Remux / 1 disagreement already passes at the audited
base with a parsed DVD source, following Bonnyread's `d82d0ce` fix.

## Reproduce in Bonnyread

```sh
data=$(./scripts/fetch-dictionarry)
BONNYREAD_DICTIONARRY_DIR="$data" go test -count=1 -run '^TestDictionarry$' -v ./internal/evaluation/customformat
```

This uses the Go regexp2 engine for both Bonnyread and the direct pattern
check. The audit covers the pinned fixtures and Bonnyread's condition engine.
Executing the historical Profilarr runner and filing upstream reports are
still pending.
