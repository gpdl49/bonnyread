# OPN-019 attribute agreement: rls vs. runtime, per kind and axis

**Measured on the current pins, both media kinds.** Stock `rls` (autobrr
fork `v0.8.1`, the eval module's pin) and the maintained runtime parsers
(`releaseparser.TVFacts`, `releaseparser.MovieFacts`) are scored against the
same assertions on every axis OPN-019 and EVL-016 name. The runtime matches
every projected assertion on every axis for both kinds. Stock rls trails it
on every measured axis of the pinned Arr corpora, and ties it on only some of
the synthetic axes. **Codec and HDR cannot be measured against the upstream
reference.** At the pins, Sonarr's and Radarr's parse models have no codec or
HDR property, so their tests can never assert them. Those two axes are
measured only against Bonnyread's synthetic examples, which are not an
upstream reference.

The OPN-019 status in `docs/spec/15-open-items.md` records this result and
its gaps. Since 2026-12-25 every unprojected Arr row is a reviewed exception
([arr-exceptions.json](arr-exceptions.json)), and OPN-019 is closed.

## Inputs

| Corpus | Reference | Kind | Cases | Entries | SHA-256 |
| --- | --- | --- | ---: | --- | --- |
| `synthetic-movie` | Bonnyread synthetic | movie | 46 | 46 title | in [JSON](attribute-agreement.json) |
| `synthetic-tv` | Bonnyread synthetic | tv | 35 | 35 title | in JSON |
| `radarr-parsertests` | Radarr `c90668a5` | movie | 831 | 699 title, 121 folder, 11 path | `ddfe169d…` |
| `sonarr-parsertests` | Sonarr `a8a82905` | tv | 1447 | 1396 title, 51 path | `fcdf148f…` |

The Arr digests are the ones `scripts/parser-corpora-manifest.json` pins, and
the evaluator refuses any other export before it parses it. The provenance
digests are `arr-provenance.json` `1eaa3bfa…` and `provenance.json`
`96b99370…`. No upstream row, title or expected value is committed. The
[machine-readable record](attribute-agreement.json) holds only counts (D24).

## Method

- `go run . -agreement` in `internal/domain/releaseparser/eval` scores each corpus
  with two parsers: `stock-rls` (the frozen D8 projection `stockRLS`, unchanged)
  and the runtime parser for the corpus kind. It writes counts only, with no
  latency, so a rerun is byte-identical. Latency stays in
  [evaluation.md](evaluation.md).
- Each axis row counts every assertion exactly once, as one of: matching,
  mismatching, invalid (the observation fails corpus validation) or
  unsupported (no observation), with a reason. A test enforces that the four
  add up to the assertion count.
- The nine required axes always appear, in a fixed order. An axis with no
  assertions is reported as `no_reference_assertions` rather than left out.
  `language_contains` is the membership form of the language axis (see
  [evaluation.md](evaluation.md#language-containment-coverage-2026-12-24)).
- Unsupported reasons for rls:
  - `entry_not_title`: path and folder cases. The rls adapter receives release
    titles only, as in the frozen D8 lane.
  - `axis_not_implemented`: rls has no hardcoded-subtitle or obfuscation
    output.
  - `no_projectable_observation`: rls supplied no value for that case.
- The "title entries only" column leaves out the `entry_not_title` cases, so it
  shows how well rls parses the titles it is given. The headline column
  counts every case.
- Comparison rules are the conformance package's: exact canonical values, with
  partial revisions compared field by field and `language_contains` as set
  membership.

## Pinned Arr reference

### Radarr (movie)

| Axis | Assertions | stock rls | rls, title entries only | runtime | rls mismatching / invalid / unsupported |
| --- | ---: | ---: | ---: | ---: | --- |
| source | 312 | 156/312 (50.0%) | 156/301 (51.8%) | 312/312 (100%) | 145 / 0 / 11 entry_not_title |
| resolution | 300 | 219/300 (73.0%) | 219/289 (75.8%) | 300/300 (100%) | 8 / 0 / 11 entry_not_title, 62 no_projectable_observation |
| modifier | 74 | 23/74 (31.1%) | 23/63 (36.5%) | 74/74 (100%) | 40 / 0 / 11 entry_not_title |
| codec | 0 | — | — | — | no reference assertions |
| HDR | 0 | — | — | — | no reference assertions |
| language | 11 | 4/11 (36.4%) | 4/4 (100%) | 11/11 (100%) | 0 / 0 / 7 entry_not_title |
| language_contains | 139 | 4/139 (2.9%) | 4/40 (10.0%) | 139/139 (100%) | 36 / 0 / 99 entry_not_title |
| group | 181 | 77/181 (42.5%) | 77/170 (45.3%) | 181/181 (100%) | 93 / 0 / 11 entry_not_title |
| revision | 336 | 325/336 (96.7%) | 325/336 (96.7%) | 336/336 (100%) | 11 / 0 / 0 |
| hardcoded_subs | 4 | 0/4 | 0/4 | 4/4 (100%) | 4 axis_not_implemented |

Structure: rls 32/173, runtime 173/173. Combined: rls 261/831, runtime
831/831. Neither had parse errors. Invalid observations: 0 for each.

### Sonarr (TV)

| Axis | Assertions | stock rls | rls, title entries only | runtime | rls mismatching / invalid / unsupported |
| --- | ---: | ---: | ---: | ---: | --- |
| source | 352 | 160/352 (45.5%) | 160/332 (48.2%) | 352/352 (100%) | 172 / 0 / 20 entry_not_title |
| resolution | 352 | 231/352 (65.6%) | 231/332 (69.6%) | 352/352 (100%) | 6 / 0 / 20 entry_not_title, 95 no_projectable_observation |
| modifier | 348 | 311/348 (89.4%) | 311/328 (94.8%) | 348/348 (100%) | 17 / 0 / 20 entry_not_title |
| codec | 0 | — | — | — | no reference assertions |
| HDR | 0 | — | — | — | no reference assertions |
| language | 22 | 6/22 (27.3%) | 6/22 (27.3%) | 22/22 (100%) | 11 / 5 / 0 |
| language_contains | 148 | 38/148 (25.7%) | 38/148 (25.7%) | 148/148 (100%) | 76 / 34 / 0 |
| group | 271 | 67/271 (24.7%) | 67/251 (26.7%) | 271/271 (100%) | 184 / 0 / 20 entry_not_title |
| revision | 359 | 348/359 (96.9%) | 348/359 (96.9%) | 359/359 (100%) | 11 / 0 / 0 |
| hash | 36 | 35/36 (97.2%) | 35/36 (97.2%) | 36/36 (100%) | 1 / 0 / 0 |

Structure: rls 10/699, runtime 699/699. Combined: rls 278/1447, runtime
1447/1447. Neither had parse errors. rls had 39 invalid observations. All of
them are language tokens that rls reports but the frozen projection's ISO
639-1 table does not map (dub and dual-language markers, Chinese script tags
and the like), plus one duplicate set member. Even if all 39 counted as
matches, rls would reach 11/22 and 72/148 on the two language axes. The rls
structure score is low because nearly every Sonarr structure case asserts an
axis the rls projection does not supply (absolute numbers, full season), as
in the D8 run; its 10 structure matches are cases that assert only a year.

## Synthetic reference (codec and HDR)

Bonnyread's authored corpora are the only assertions on codec and HDR. They
show what a parser does on Bonnyread's examples, not agreement with an Arr
parser.

| Axis | Movie: rls | Movie: runtime | TV: rls | TV: runtime |
| --- | ---: | ---: | ---: | ---: |
| source | 34/36 | 36/36 | 28/28 | 28/28 |
| resolution | 29/34 (5 no observation) | 34/34 | 32/32 | 32/32 |
| modifier | 6/6 | 6/6 | 2/2 | 2/2 |
| codec | 32/32 | 32/32 | 30/30 | 30/30 |
| HDR | 4/4 | 4/4 | 2/2 | 2/2 |
| language | 7/7 | 7/7 | 3/3 | 3/3 |
| language_contains | — | — | — | — |
| group | 38/42 | 42/42 | 30/34 | 34/34 |
| revision | 4/4 | 4/4 | 5/5 | 5/5 |
| hash | — | — | 1/1 | 1/1 |
| obfuscated | 0/2 (not implemented) | 2/2 | 0/1 (not implemented) | 1/1 |

Structure: movie rls 31/39, runtime 39/39. TV rls 21/35, runtime 35/35.
Combined: movie rls 30/46, runtime 46/46. TV rls 21/35, runtime 35/35.

## Gaps

These are stated explicitly. Gap 2 is resolved by reviewed exceptions; the
others stand:

1. **Codec and HDR have no upstream reference.** At the pins, Sonarr's
   `ParsedEpisodeInfo` and `QualityModel` and Radarr's `ParsedMovieInfo` and
   `QualityModel` have no codec or HDR property, so the ported
   `QualityParser` and `LanguageParser` tests cannot assert either axis.
   Agreement on these axes needs another reference, such as reviewed
   synthetic cases or Dictionarry custom-format conditions. It cannot come
   from the Arr tests.
2. **Unprojected upstream rows.** The Radarr export emits 764 of 1,034 inline
   rows plus 67 generator cases. The Sonarr export emits 1,355 of 1,608 inline
   rows plus 92 generator cases. Every skipped row is a reviewed exception with
   its upstream line in [arr-exceptions.json](arr-exceptions.json); the classes
   are in [arr-audit.md](arr-audit.md#reviewed-exceptions-2026-12-25). None of
   them asserts an axis this record measures in a form the corpus can hold.
3. **rls is not scored on path or folder entries.** That covers 132 Radarr
   cases (11 path, 121 folder) and 51 Sonarr path cases. They stay in rls's
   denominators as `entry_not_title`, and the "title entries only" column
   shows the rate without them.
4. **The rls projection is frozen.** It is the D8 adapter, unchanged, so the
   recorded D8 TV results still reproduce. Its ISO table produces the 39
   Sonarr invalid language observations, and it omits a resolution key when
   rls has none (the `no_projectable_observation` counts).
5. **Custom-format agreement for rls** stays unmeasured (see
   [dictionarry-audit.md](dictionarry-audit.md)).

The runtime floors require every assertion: [floors.json](floors.json)
(Radarr, unchanged) and [sonarr-floors.json](sonarr-floors.json) (Sonarr,
re-baselined to 1447/1447 on 2026-12-25).

## Reproduce

From the Bonnyread root in fish. The Arr part needs network access to fetch
the pinned sources. Keep the export in the disposable directory.

```fish
if set export_dir (./scripts/fetch-parser-corpora); and string match -q '/tmp/bonnyread-parser-corpora-*/export' -- $export_dir
    set run_dir (path dirname $export_dir)
    pushd internal/domain/releaseparser/eval
    GOMAXPROCS=1 go run . -agreement -arr-export $export_dir > $run_dir/agreement.json
    and diff ../../../../testdata/release-parser/attribute-agreement.json $run_dir/agreement.json
    BONNYREAD_SONARR_EXPORT=$export_dir go test -count=1 -run 'Agreement' -v .
    popd
    rm -rf -- $run_dir
else
    echo 'fetch-parser-corpora failed; nothing was written or removed' >&2
end
```

`TestAttributeAgreementRecord` always runs. It checks that the record's
synthetic rows reproduce, that every assertion is accounted for once, that
every required axis is present, that the runtime agrees fully, and that
go.mod still pins the rls version the record names.
`TestAttributeAgreementArr` uses the private export and needs the whole
record to reproduce byte for byte. It logs only counts. The fetch is checked before
anything is redirected or removed, and only the script's own temporary
directory is deleted. To record a new
measurement after a deliberate parser or pin change, write the `go run`
output over `attribute-agreement.json`, then update this report.

Measured 2026-12-25 on darwin/arm64 with Go 1.27.5, and re-recorded the same
day on linux/amd64 with Go 1.27.1 after the Sonarr corpus grew to 1,447 cases.
The counts do not depend on the host.
