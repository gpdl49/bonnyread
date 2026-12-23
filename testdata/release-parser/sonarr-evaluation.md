# Sonarr TV parser floor (E1.1)

The runtime TV parser (`internal/releaseparser/tv`, projected by
`releaseparser.TVFacts`) is scored against the pinned Sonarr `ParserTests`
export. Only aggregate counts and case IDs are recorded here (D24); the
export stays in a disposable directory.

## Run locally

From the repository root:

```sh
export_dir=$(./scripts/fetch-parser-corpora)
trap 'rm -rf -- "${export_dir%/*}"' EXIT
cd internal/releaseparser/eval
BONNYREAD_SONARR_EXPORT="$export_dir" GOMAXPROCS=1 \
  go test -count=1 -run '^TestSonarrRuntimeFloor$' -v .
```

The test also reads `BONNYREAD_RADARR_EXPORT` when `BONNYREAD_SONARR_EXPORT`
is unset, because one export directory holds both corpora. Without either
it skips. The CI `parser-floor` job currently runs only
`^TestRadarrRuntimeFloor$`; adding `|^TestSonarrRuntimeFloor$` to its
`-run` pattern gates the TV floor with no other change.

[sonarr-floors.json](sonarr-floors.json) pins the export
(`sonarr-tv.json` SHA-256 from `scripts/parser-corpora-manifest.json`) and
`arr-provenance.json`. Any change to `arr-provenance.json` needs its new
SHA-256 in `provenance_sha256`.

## Results at the Sonarr pin (2026-12-23)

| Axis | Before (main 87fa3db) | After |
| --- | ---: | ---: |
| Structure | — | 524/524 |
| Source | — | 260/260 |
| Resolution | — | 260/260 |
| Modifier | — | 256/256 |
| Group | — | 204/204 |
| Hash | — | 36/36 |
| Language | — | 9/9 |
| Combined | — | 996/996 |

Before this change the production TV code had matchers only (single
episode, daily, coverage), which need the series title and target numbers
as input and cannot project a corpus row. The best earlier measurement
was the frozen D8 Arr cascade candidate in the evaluator: structure
178/524 and combined 579/996.

The parser is a regexp2 port of Sonarr's ordered `ReportTitleRegex`
cascade with `ParseMatchCollection`, plus Sonarr's `QualityParser`,
`ReleaseGroupParser` and `LanguageParser.ParseLanguages`. See
[the TV notice](../../internal/releaseparser/tv/NOTICE.arr.md). Codec,
HDR, hardcoded subtitles and obfuscation, which Sonarr does not parse,
come from the shared runtime movie attribute rules. All 35 synthetic TV
assertions in [tv.json](tv.json) also conform (`TestSyntheticTVCorpus`).

Every floor minimum equals its total and `known_failures` is empty, so
any mismatch is a regression. A deliberate mutation (SDTV at 576 lines)
failed the floor with 23 new resolution mismatches, logged by case ID.

## Limits

- The exporter projects 996 Sonarr assertion rows. Rows it skips
  (partial revisions, rejections, unprojected helpers) stay unmeasured.
- Sonarr's check that drops a trailing quality bracket before matching
  uses a fixed token list instead of the full quality parser.
- Languages without an ISO 639-1 code fold to pt, es or nl, and
  Original is not reported.
- The future air date check uses the wall clock, as Sonarr does.
- Production evaluation (`internal/evaluation`) still uses the TV
  matchers; wiring `tv.Parse` into release evaluation is separate work.
