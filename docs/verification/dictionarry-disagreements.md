# Dictionarry v2 custom-format comparison

The 2026-12-29 run compared 1,291 Radarr movie samples and 443 Sonarr series samples with all 256 formats. Of 443,904 pairs, 9,364 matched in both engines, 434,177 matched in neither, 329 matched only in Bonnyread and 34 matched only in Profilarr. The [checked list](../../scripts/dictionarry-differences.json) identifies each remaining difference by `test_releases.id` and `custom_formats.id` at the pins. Each row records the two match booleans in Bonnyread, Profilarr order. The test verifies the cause and fails if a difference appears, disappears or changes direction.

## Inputs and limits

Both engines receive each sample's declared languages. The [driver](../../scripts/dictionarry-oracle/driver.mjs) records the original language for each of the 12 entities by kind and TMDb ID. Bonnyread receives that as the item's original language. Profilarr receives the additional literal `Original` exactly when the declared list includes that language. Its evaluator looks for the literal token, while Bonnyread resolves the item language per EVL-040. Without the original-language facts and mapping, formats 254, 255 and 257 accounted for 3,558 disagreements. A condition-by-condition control in the driver verified that adding the token changed only conditions on `Original`, including required, negated and except conditions.

Every pinned sample declares at least one language. For an empty list, Profilarr falls back to its parser's languages. Bonnyread also falls back to parsed languages and resolves a sole unknown language to the item language under EVL-029. No empty-list difference occurs at this pin.

Five Radarr formats and four Sonarr formats have indexer-flag conditions. Profilarr's entity evaluator gives those conditions a raw false result and has no flag input. Bonnyread receives a known empty flag set with neutral download and upload factors. Flag presence, absence, requirement and negation are also exercised with synthetic inputs in the Go suite. Profilarr likewise has no size input and gives size conditions a raw false result. The pinned formats include zero size conditions.

After the per-Arr filter, seven Radarr formats and fourteen Sonarr formats have no conditions. The entity-testing route treats them as misses. The Bonnyread comparison applies the same applicability boundary and counts those pairs in the matrix.

## Verified differences

| Cause in the checked list | Pairs | Evidence |
| --- | ---: | --- |
| `radarr-disc-resolution` | 265 | At the pinned Radarr commit, `QualityParser.ParseQuality` selects the BR-DISK quality with a fixed 1080p resolution. Bonnyread's port agrees. Profilarr retains the separately parsed title resolution, 2160p on 237 pairs and unknown on 28. |
| `radarr-remux-resolution` | 3 | The pinned Radarr parser selects Remux-1080p. Profilarr retains a 720p token as the resolution. This changes the format's resolution condition. |
| `radarr-last-source` | 7 | The pinned Radarr parser uses the last source match and selects WEB-DL. Profilarr uses the first source match and selects television. The three releases are 290, 886 and 1286. All three lack a Profilarr movie title and still return parse facts. The source precedence explains the difference. |
| `sonarr-release-group` | 6 | On releases 1321, 1486 and 1564, the pinned Sonarr release-group parser and Bonnyread select the same group. Profilarr selects a different group. The result changes two formats on each release. |
| `except-original-in-multilingual-release` | 82 | Format 255 asks for a language other than the original. Under EVL-040, Bonnyread matches a multilingual release containing the original and another language. Profilarr rejects it when the original token is present. The test predicts both outcomes for every sample for formats 254, 255 and 257, including their negation and except clauses. |

The parser findings were cross-checked with the pinned Arr quality and release-group methods in a disposable probe and the ported parser floors. The lane verifies each listed parser difference by substituting only Profilarr's conflicting fact and rerunning the Bonnyread condition set. All pairs fall into the causes above. The prefilter check also found no difference in 1,156,578 filtered and unfiltered comparisons.

The comparison found two Bonnyread faults. Movie group detection missed groups ahead of trailing annotations or ignored an explicit bracketed group. The TV custom-format facts adapter used movie quality and group detection instead of the Sonarr port. Both changes have synthetic tests, and the pinned Arr floors still pass.

## Movie-title observations

The pinned Profilarr route evaluated all 57 releases with an empty `movieTitles` array. The checked list's `missingMovieTitle` object records those release IDs. A value of `true` means Bonnyread also did not parse the movie title. Bonnyread read one, ID 285. The lane checks both parsers' title status for all 57, and fails on any addition or removal. It compares the reported condition facts for these cases in the same pass as all other releases.

The driver fails on missing parse results, failing parser requests, invalid regexes, timeouts and missing release or format results. It checks exceptions from the original matching handlers because a false result from those handlers can also mean a timeout or invalid pattern.

## TV runtime parity

The TV comparison exercises the production incumbent parser for all 443 series samples. It checks the facts against the format tester, supplies the sample's declared languages and empty flags, and uses the production facts for the Profilarr comparison. Episode and season candidates use the same Sonarr attributes as the incumbent parser. Synthetic tests exercise both candidate entry points, files and in-flight grabs, including a daily title and a standard-numbered release with a leading anime subgroup.

Compared with the previous full-name movie parse for TV incumbents, 16 of the 443 names changed quality and five changed group, for 21 distinct names. Among the 406 samples that could be placed by the old strict candidate matcher using their parsed identity, 15 changed quality and four changed group relative to the old movie parse from the coordinate onward. The other 37 still participate in the incumbent and format comparison.

On those 406 names, Sonarr gave identical quality from the full name and from the coordinate onward. The full-name rule nevertheless matters when a series-name token also names a resolution. The synthetic “first Sonarr resolution” case verifies that Sonarr reads the first resolution token. The “source word in series name” case verifies that a later WEB-DL source token wins. The ported Sonarr and Radarr corpus results are unchanged.
