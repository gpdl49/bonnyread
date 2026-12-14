# D8 release parser comparison

**Keep the Arr cascade on regexp2 as the D8 fallback.** On the pinned Arr
projection, the hybrid lost on source, resolution, modifier and release group
for both media kinds, and on Sonarr language. Its Radarr movie structure score
was higher (56/124 vs. 51/124), but EVL-017 requires agreement at least as
high on every attribute axis. The cascade also matched more of the projected
cases overall (948/1,541 vs. 542/1,541). Neither candidate demonstrated a path
to 100% agreement on the full reference suites. OPN-019 remains open and
RDM-013 has a measured partial result under the existing fallback.

## Candidates and measurement

- `stock-rls` calls the autobrr fork at `v0.8.1` and uses the baseline
  projection. It receives a title and projects the single season and episode
  supplied by the fork, where available.
- `arr-cascade` uses the four acquisition regexp2 expressions frozen at PR #6’s
  comparison baseline. It uses those expressions for movie title/year, resolution,
  WEB-DL and H.264, alongside a limited port of Arr's ordered TV numbering,
  QualityParser, LanguageParser and ReleaseGroupParser behavior. The evaluation
  adds codec and HDR tag detection for the synthetic comparisons. It projects
  recognized TV forms and common movie IDs and editions. The port shares
  a rule set across the two media kinds, uses supplied kind hints when
  available and tries TV numbering before movie rules on unhinted input.
  See the [port's source and license notices](../../internal/releaseparser/eval/NOTICE.arr.md).
- `rls-hybrid` uses the same rls attribute projection as stock. It uses the
  recognized cascade numbering and date fields, tries the cascade for a
  missing title and movie editions, and adds movie IDs from the cascade. It
  retains stock observations if the cascade finds no applicable structure.
- `runtime-movie` runs the movie parser called by acquisition and projects its
  typed results onto the movie corpus axes. [Runtime rules and notices](../../internal/releaseparser/movie/NOTICE.arr.md)

One untimed pass and one timed pass per candidate and corpus, in corpus order.
Samples cover the adapter call, including regex matching, tokenization where
applicable, and Go projection. Compilation, source loading, fixture reading
and comparison are outside the timed calls. Percentiles use nearest rank.
This was a single run on 2026-12-14 on an Apple M1 Pro (8 performance and 2
efficiency cores), macOS 27.2.1 (26B131), Go 1.27.4 darwin/arm64,
`GOMAXPROCS=1`. Each synthetic p99 is the maximum from 32 or 34 samples.
Use the latency measurements as observations for these projections on this host.

## Agreement

Structure is the fraction of cases with structure assertions whose asserted
fields all matched. Attribute columns count matching assertions out of all
assertions for that axis and kind. Combined requires every asserted field in a
case to match. Unsupported observations count as failures. A dash means the
projection contains zero assertions for that axis. The 12 PR #6 candidate/corpus runs recorded zero parse errors and zero invalid
observations.

| Corpus | Candidate | Structure | Source | Resolution | Modifier | Codec | HDR | Language | Group | Revision | Combined | p50 / p99 (µs) |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Synthetic movie | stock rls | 28/33 (84.8%) | 31/31 | 28/28 | 5/5 | 32/32 | 4/4 | 6/6 | 32/32 | 4/4 | 27/34 | 153.000 / 260.208 |
| Synthetic movie | Arr cascade | 31/33 (93.9%) | 30/31 | 27/28 | 5/5 | 32/32 | 4/4 | 6/6 | 32/32 | 4/4 | 29/34 | 52.666 / 89.916 |
| Synthetic movie | rls hybrid | 29/33 (87.9%) | 31/31 | 28/28 | 5/5 | 32/32 | 4/4 | 6/6 | 32/32 | 4/4 | 28/34 | 169.875 / 275.416 |
| Synthetic movie | Runtime movie | 33/33 (100.0%) | 31/31 | 28/28 | 5/5 | 32/32 | 4/4 | 6/6 | 32/32 | 4/4 | 34/34 | 59.750 / 97.500 |
| Synthetic TV | stock rls | 21/32 (65.6%) | 25/25 | 29/29 | 2/2 | 27/27 | 2/2 | 3/3 | 27/31 | 5/5 | 21/32 | 268.708 / 465.458 |
| Synthetic TV | Arr cascade | 32/32 (100.0%) | 25/25 | 29/29 | 2/2 | 27/27 | 2/2 | 3/3 | 31/31 | 5/5 | 31/32 | 53.667 / 178.334 |
| Synthetic TV | rls hybrid | 31/32 (96.9%) | 25/25 | 29/29 | 2/2 | 27/27 | 2/2 | 3/3 | 27/31 | 5/5 | 27/32 | 146.833 / 209.250 |
| Sonarr TV | stock rls | 0/524 (0.0%) | 128/260 | 185/260 | 241/256 | — | — | 4/9 | 66/204 | — | 167/996 | 187.209 / 579.791 |
| Sonarr TV | Arr cascade | 178/524 (34.0%) | 238/260 | 225/260 | 244/256 | — | — | 7/9 | 190/204 | — | 579/996 | 58.625 / 140.708 |
| Sonarr TV | rls hybrid | 150/524 (28.6%) | 128/260 | 185/260 | 241/256 | — | — | 4/9 | 66/204 | — | 317/996 | 199.750 / 695.083 |
| Radarr movie | stock rls | 32/124 (25.8%) | 127/245 | 175/237 | 17/55 | — | — | 4/4 | 77/170 | — | 201/545 | 180.750 / 697.750 |
| Radarr movie | Arr cascade | 51/124 (41.1%) | 215/245 | 207/237 | 28/55 | — | — | 4/4 | 140/170 | — | 369/545 | 59.125 / 159.292 |
| Radarr movie | rls hybrid | 56/124 (45.2%) | 127/245 | 175/237 | 17/55 | — | — | 4/4 | 77/170 | — | 225/545 | 214.625 / 569.375 |
| Radarr movie | Runtime movie | 111/124 (89.5%) | 216/245 | 204/237 | 28/55 | — | — | 4/4 | 131/170 | — | 426/545 | 63.500 / 163.417 |

The runtime rows come from a separate local run on the same machine and Go
version using the same corpus hashes. Both recorded zero parse errors, invalid
observations and expected differences. The synthetic suite also matched
obfuscation 2/2, and the Radarr projection matched hardcoded subtitles 4/4.
The runtime parser improved structure and combined agreement on the measured
Radarr projection. Resolution (204/237) and group (131/170) still trail the
original cascade (207/237 and 140/170). The 2026-12-14 hardening pass added
compact resolution tokens such as `BD2160p` and last-match selection for
exception and known bracket groups, which raised them from 202/237 and
128/170; the runtime Radarr row was re-measured after that change. Full
reference parity remains open.

`go test -bench` on the 34 synthetic cases measured a median of **59.2 µs**
across five reported p50 values (56.9–61.3 µs). Each iteration called the typed
runtime parser and cycled through the corpus. Mean iteration times ranged from
56.6 to 67.0 µs, with 70 allocations per iteration. The evaluator table includes
the additional projection to corpus axes.

[Machine-readable results](arr-results.json) include hash, hardcoded subtitle
and obfuscation counts, the exact input hashes, and per-implementation
unsupported counts by axis and reason. `axis_not_implemented` means the adapter
omits the axis entirely. `no_projectable_observation` means the adapter did
not supply a value for a row on an axis it can otherwise emit. In Sonarr,
stock rls has 516 unsupported absolute-number and 516 unsupported full-season
observations, including empty/false assertions. The cascade and hybrid each
left 157 unsupported on those axes. All three left four Radarr hardcoded
subtitle assertions unsupported. The cascade lost to stock on Sonarr hashes
(29/36 vs. 35/36).

| Export coverage | Sonarr TV | Radarr movie |
| --- | ---: | ---: |
| Inline rows discovered | 1,608 | 1,034 |
| Emitted | 996 (61.9%) | 545 (52.7%) |
| Skipped | 612 | 489 |
| Generator declarations omitted | 3 | 2 |
| Partial revision assertions omitted | 309 | 286 |
| Membership-only language assertions omitted | 153 | 40 |

The Arr totals cover the projection, with overlapping omitted-assertion
reasons recorded for all discovered rows. The exporter audit has the per-file
inventory, license basis and the full skip and omission counts. The pinned
Arr tests contribute zero codec, HDR and complete revision assertions.
Synthetic results only measure agreement with Bonnyread's versioned examples
on those axes. The pinned Dictionarry dataset has **zero custom-format
reference assertions** after SQL replay, so CF agreement remains unmeasured
for all three candidates. [Arr extraction audit](arr-audit.md) ·
[Dictionarry audit](dictionarry-audit.md)

## Regex coverage

The inventory counts named cascade declarations used by each candidate,
including the four frozen acquisition expressions. Each expression is tested
with Go `regexp.Compile` unchanged, with case-insensitivity passed as an
equivalent inline option where enabled. This is a compile check. For
instance, RE2 and regexp2 differ in Unicode word boundaries, so compile
success alone does not establish matching equivalence. The timing run
executes the entire cascade inventory on regexp2. Both rls candidates use
the fork's Go `regexp` path. The fork's internal expanded pattern count is
outside this inventory.

| Candidate | Cascade rules | Compile in RE2 unchanged | Require regexp2 syntax |
| --- | ---: | ---: | ---: |
| Stock rls | 0 | — | — |
| Arr cascade | 40 | 24 (60.0%) | 16 (40.0%) |
| rls hybrid | 14 | 6 (42.9%) | 8 (57.1%) |

| Rule | Features unavailable in RE2 | Hybrid uses rule |
| --- | --- | --- |
| `acquisition.structure` | Negative lookahead | Yes |
| `acquisition.resolutions` | Negative lookbehind, negative lookahead | |
| `preprocess.tracker_prefix` | Positive lookahead | Yes |
| `structure.tv_episode`, `structure.tv_x_episode`, `structure.tv_season` | Negative lookbehind, negative lookahead | Yes |
| `structure.tv_daily` | Negative lookbehind, negative lookahead, named backreference to date separator | Yes |
| `structure.tv_absolute` | Positive lookahead | Yes |
| `quality.source`, `language.name_or_tag` | Negative lookahead | |
| `quality.anime_bluray`, `group.exceptions_bracket` | Positive lookbehind, positive lookahead | |
| `quality.brdisk` | Negative lookahead, positive lookahead | |
| `language.uppercase_tag` | Negative lookbehind, negative lookahead | |
| `group.anime` | Negative lookahead, negative lookbehind | Yes |
| `group.dash_or_bracket` | Negative lookahead, negative lookbehind, named backreference to group suffix | |

## Reproduce

From the Bonnyread root in fish, populate disposable local copies of the exact
upstream pins or set the two source paths to existing clones with those commits.
The exporter reads git objects at the pins in either case.

```fish
set eval_run (mktemp -d /tmp/bonnyread-parser-eval.XXXXXX)
set sonarr_src "$eval_run/Sonarr"
set radarr_src "$eval_run/Radarr"
git init -q "$sonarr_src"
git init -q "$radarr_src"
git -C "$sonarr_src" fetch -q --depth 1 https://github.com/Sonarr/Sonarr.git a8a82905e7cebad06a8414d84124cd13899abb89
git -C "$radarr_src" fetch -q --depth 1 https://github.com/Radarr/Radarr.git c90668a520664ad0c91812cfee57c41928ad2148

for trial in first second
    python3 -I -B internal/releaseparser/eval/arr_export.py \
        --sonarr "$sonarr_src" --radarr "$radarr_src" --out "$eval_run/$trial" \
        --check-provenance testdata/release-parser/arr-provenance.json
end
diff -qr "$eval_run/first" "$eval_run/second"

python3 -I -B -m unittest discover -s internal/releaseparser/eval -p arr_export_test.py
go test ./...
go vet ./...
./scripts/check
cd internal/releaseparser/eval
go test ./...
go vet ./...
GOMAXPROCS=1 go run . > "$eval_run/synthetic.json"
GOMAXPROCS=1 go run . \
    -provenance ../../../testdata/release-parser/arr-provenance.json \
    -files "$eval_run/first/sonarr-tv.json,$eval_run/first/radarr-movie.json" \
    > "$eval_run/arr-comparison.json"
```

The first and second exports matched byte for byte. Keep exported corpora and
any `-details` output in the disposable directory. Compare reproduced
agreement and engine inventory against the committed PR #6 aggregates with jq.
Timing samples vary by run.

```fish
jq -s '{engines: .[1].engines, corpora: (.[0].corpora + .[1].corpora)} |
    .engines |= map(select(.implementation != "runtime-movie")) |
    .corpora[].implementations |= map(select(.name != "runtime-movie")) |
    del(.corpora[].implementations[].p50_ns, .corpora[].implementations[].p99_ns)' \
    "$eval_run/synthetic.json" "$eval_run/arr-comparison.json" > "$eval_run/reproduced.json"
jq '{engines, corpora} |
    del(.corpora[].implementations[].p50_ns, .corpora[].implementations[].p99_ns)' \
    ../../../testdata/release-parser/arr-results.json > "$eval_run/recorded.json"
diff -u "$eval_run/recorded.json" "$eval_run/reproduced.json"
```

To print the runtime movie aggregates and run the standalone parser benchmark
and fuzz target from the repository root:

```fish
jq '.corpora[] | .id as $id | .implementations[] |
    select(.name == "runtime-movie") | {corpus: $id} + .' \
    "$eval_run/synthetic.json" "$eval_run/arr-comparison.json"
GOMAXPROCS=1 go test ./internal/releaseparser/movie -run='^$' \
    -bench=BenchmarkMovieSyntheticCorpus -benchmem -count=5 -cpu=1
go test ./internal/releaseparser/movie -run='^$' \
    -fuzz=FuzzMovieParse -fuzztime=30s -parallel=2
```
