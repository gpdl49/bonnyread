# Dictionarry v1 disagreements (E1.3)

The original list had 40 cases. PR [#54](https://github.com/gpdl49/bonnyread/pull/54) fixed `v1/cf/DVD Remux/1` and removed it from the list. The movie parser now preserves the DVD source on a DVD remux, covered by `TestParseMovieDVDRemuxKeepsDVDSource`. The pinned format test also passes with the parsed DVD source. The other 39 cases have upstream fixture or pattern discrepancies. The pinned lane still runs and accounts for each in [the pending list](../../scripts/dictionarry-pending.json).

## Reference run

`scripts/fetch-dictionarry` verifies the fixture files against the repository's hash manifest. The v1 input is Dictionarry commit [`5ba1f9f`](https://github.com/Dictionarry-Hub/database/tree/5ba1f9f163fc9b2aacefe14636f07106802a52d4).

For each of the 400 v1 pattern cases, I passed the original decoded YAML strings to Microsoft's `System.Text.RegularExpressions.Regex.Match` on .NET 8.0.34 with invariant culture and a 100 ms timeout. I used `RegexOptions.IgnoreCase` to match PRF-099 and ran `RegexOptions.None` as a case-sensitivity control. I compared the `IgnoreCase` result with the match boolean from Bonnyread's normalised and filtered matcher on the same input. All 400 agreed, including the 34 disagreements with the YAML expectations. Four of those cases agree with their YAML expectation under `None`. The case-sensitivity control establishes the effect of the flag without determining the historical Profilarr runner's options.

For the five pending custom-format cases, I evaluated the converted v1 condition sets in explain mode with facts from the movie parser. I also ran .NET `IgnoreCase` on each of the two linked release-group patterns against each parsed group value. All ten booleans agreed with the corresponding Bonnyread condition trace. The required Blu-ray source and the release-group group passed in all five cases. The required resolution failed in all five. Replacing only the resolution fact with the required value made each format pass. The saved v1 results cover only the two group regex conditions.

## Upstream report drafts

All case numbers below are test IDs in the named v1 YAML records at the pin above.

| Cases | Reference evidence | Draft report |
| --- | --- | --- |
| ASL 3, 4 · DS4K 3, 4 · HDTV 3, 4 | YAML expects matches. .NET finds none. These three files and `h265.yml` have identical ordered input/expectation pairs. The two claimed positives carry H265 and none of the respective patterns' tokens. | **Replace shared H265 fixtures in ASL, DS4K and HDTV.** Give each pattern a positive fixture with its own token and retain the H265 inputs as negatives where appropriate. |
| BBC iPlayer 1, 2, 4 · Dropout TV 1, 2, 4 | YAML expects matches. .NET finds none. Both files have the same ordered input/expectation pairs as Apple TV+. The inputs use `APTV` or `Apple TV+` and lack the standalone `iP` or `DRPO` tokens required by the affected patterns. | **Replace Apple TV+ fixtures in BBC iPlayer and Dropout TV.** Add positive examples for `iP` and `DRPO` to the corresponding files. |
| AVC 1–5 | AVC and HEVC have identical ordered input/expectation pairs. IDs 1–3 expect matches and use `H.265`, `x265`, and `HEVC` respectively. .NET rejects all three. IDs 4–5 expect misses and .NET matches `H.264` and `x264`. Only ID 4 flips under case-sensitive matching. | **Give AVC its own fixture expectations.** Treat the HEVC examples as AVC negatives and the 264 examples as AVC positives under case-insensitive matching. |
| B&W 1 | YAML expects a match. .NET finds none. The input contains `Black and White 2007`. The long-form branch requires four digits before the colour phrase, and the input lacks the short-form marker. | **Align the B&W fixture with the intended year placement.** If the long-form pattern is meant to require the year first, add a positive with the year before the phrase and mark this case negative. If year-after-colour titles should match, update the pattern and cover both orders. |
| HDR10 (Missing Groups) 1, 3 | YAML expects matches. .NET finds none. The group names in the inputs are `HDS` and `Aisha@RFX`. The pattern contains neither group and does not match anywhere else in either input. | **Align the Missing Groups fixtures with the group list.** Replace the positives with listed groups or update membership if these two groups are intended to match. |
| HDR10 (Negation) 1–3 | YAML expects raw matches. .NET finds no `BHDStudio` token in any of the three. The `HDR10 (Missing)` format uses this pattern on a negated release-group condition. The three expectations agree with the inverted condition boolean. | **Test HDR10 negation at the condition level.** Expect a raw regex miss for these inputs. Cover the inversion separately in the format and include a `BHDStudio` example to exercise rejection by the negated condition. |
| Max Rename 1, 5 · iTunes Rename 2–4 | YAML expects matches. .NET finds none. Each rename suite shares its ordinary service suite's ordered input/expectation pairs. The rename patterns require an adjoining square bracket. Max 1 and 5 and iTunes 4 have bare tokens. iTunes 2 and 3 contain the long form `iTunes`, outside the short-token pattern. | **Give the rename patterns bracketed fixtures.** Add positives such as `[MAX]` and `[iT]` and assert the intended behavior for the bare and long-form names separately. |
| Repack1 2 · Roku 2, 3 | YAML expects misses. .NET `IgnoreCase` matches `Proper` in `Proper.Pronouns` and `Roku` in `Yuujinchou Roku`. `None` misses in all three. | **Clarify case-insensitive false positives for Repack1 and Roku.** Run the fixtures with the consumer's case-insensitive flags. If these are intended negatives, constrain the token context and add genuine release-marker positives. |
| x264 3–5 | YAML expects misses. .NET matches `DVDRip` in IDs 3 and 5. ID 4 contains both `DVDRip` and `x264`, and .NET selects the latter. | **Align x264 expectations with the DVDRip alternative.** If DVDRip alone should match, make IDs 3 and 5 positives. Otherwise, revisit the alternative. ID 4 also has an explicit `x264` token and needs its own corrected expectation or an explicit exclusion. |

### Balanced tier fixtures omit required resolution

**Draft report.** Five v1 positives pass the saved release-group checks and fail against the current complete custom format. Their title resolution tokens agree with the movie parser output below. The saved results omit the required source and resolution checks. Please rerun the fixtures against the full format and use the required resolution for positive examples, or mark the current titles as negatives.

| Format | ID | Required resolution | Title and parsed resolution | Matching release-group condition |
| --- | --- | --- | --- | --- |
| 2160p Balanced Tier 3 | 1 | 2160p | 1080p | hallowed |
| 2160p Balanced Tier 3 | 3 | 2160p | 720p | BHDStudio |
| 720p Balanced Tier 1 | 1 | 720p | 1080p | hallowed |
| 720p Balanced Tier 1 | 2 | 720p | 2160p | hallowed |
| 720p Balanced Tier 1 | 4 | 720p | 2160p | BHDStudio |

## Reproduce the pattern oracle

From the repository root, use Mike Farah's `yq` and `jq` to decode the pinned YAML into a temporary file. The output shows record IDs and match booleans.

```sh
data=$(./scripts/fetch-dictionarry)
scratch=$(mktemp -d)
dotnet new console --framework net8.0 --output "$scratch/oracle"
yq -o=json -I=0 '
  . as $pattern | .tests[] |
  {"ID": ($pattern.name + "/" + (.id | to_string)),
   "Pattern": $pattern.pattern, "Input": .input, "Expected": .expected}
' "$data"/database-v1/regex_patterns/*.yml | jq -s . > "$scratch/cases.json"
```

Replace the generated `Program.cs` with this program and run `dotnet run --project "$scratch/oracle" -- "$scratch/cases.json"`. Expect 400 rows evaluated and 34 IDs printed.

```csharp
using System.Globalization;
using System.Text.Json;
using System.Text.RegularExpressions;

CultureInfo.CurrentCulture = CultureInfo.InvariantCulture;
var rows = JsonSerializer.Deserialize<Fixture[]>(File.ReadAllText(args[0]))!;
var timeout = TimeSpan.FromMilliseconds(100);
foreach (var row in rows)
{
    bool actual = Regex.IsMatch(row.Input, row.Pattern, RegexOptions.IgnoreCase, timeout);
    if (actual != row.Expected)
    {
        bool control = Regex.IsMatch(row.Input, row.Pattern, RegexOptions.None, timeout);
        Console.WriteLine($"{row.ID} expected={row.Expected} ignoreCase={actual} caseSensitive={control}");
    }
}
Console.WriteLine($"Evaluated {rows.Length} cases");

record Fixture(string ID, string Pattern, string Input, bool Expected);
```

Run the pinned Bonnyread lane against the same fetch.

```sh
BONNYREAD_DICTIONARRY_DIR="$data" go test -count=1 -run '^TestDictionarry$' -v ./internal/evaluation/customformat
```

The lane reported 366 of 400 v1 pattern cases and 40 of 45 current v1 custom-format cases passing, with the remaining 39 accounted for above. It separately counted 241 stale custom-format cases and confirmed zero prefilter differences or timeouts across 786,156 comparisons. The v2 pin has no custom-format test rows.
