# Release-parser golden corpus, version 1

This review draft contains 46 movie cases and 32 TV cases. The inputs and
expected results are synthetic. The two Lantern Harbor cases reuse Bonnyread's
own controlled movie identity. See [provenance.json](provenance.json) for the
authorship record. This corpus starts the RDM-005 fixture work. Sonarr and
Radarr reference parity remains an acceptance requirement under EVL-006 and
EVL-010.

## Run the harness

From the repository root:

```sh
go test -count=1 -v ./internal/domain/releaseparser/...
```

### Parser corpora floor (CI lane)

CI fetches the pinned Sonarr and Radarr `ParserTests` sources at the commits
listed in this README, verifies `scripts/parser-corpora-manifest.json`, runs
`internal/domain/releaseparser/arr_export.py` into a disposable directory, and
scores the runtime movie and TV parsers against the exported Radarr and Sonarr corpora. Upstream
fixture text never enters the repository (D24).

The exporter retains its historical path in pinned provenance and exception
records. Keeping its source byte-identical also preserves its digest and its
guard against writing private corpora inside the checkout.

Local run from the repository root:

```sh
export_dir=$(./scripts/fetch-parser-corpora)
trap 'rm -rf -- "${export_dir%/*}"' EXIT
cd internal/domain/releaseparser/eval
BONNYREAD_RADARR_EXPORT="$export_dir" GOMAXPROCS=1 \
  go test -count=1 -run '^TestRadarrRuntimeFloor$' -v .
```

Optional reuse of existing clones that already contain the pins:

```sh
./scripts/fetch-parser-corpora --sonarr-source /path/to/Sonarr --radarr-source /path/to/Radarr
```

### Pending corpora (EVL-015)

The manifest also pins the parser tests of Lidarr (`v3.1.6.5079`), Bookshelf
(develop `3ac41f7e`, which has no release tag), and Kapowarr (`V1.3.2`, `tests/Tbackend/base/*.py`). These entries are marked
`"extract": false`: no extractor projects them into assertions yet, and no
domain parser consumes them. To fetch them at their pins and verify every hash
(the command fails closed and writes nothing to the repository), run:

```sh
./scripts/fetch-parser-corpora --pending
```

Minimum floors are in [floors.json](floors.json). See [evaluation.md](evaluation.md#local-radarr-floor).

The same job reproduces the OPN-019 per-axis comparison of stock rls and the
runtime parsers byte for byte (`TestAttributeAgreementArr`); see
[attribute-agreement.md](attribute-agreement.md).

The movie conformance test runs the runtime parser against every committed
movie fixture. The harness also tests comparison, reporting and input
validation with a fixture-backed test double.
To evaluate a candidate, load the manifest with `LoadProvenance`, load each
corpus with `LoadCorpus`, and pass the corpus and a `ParseFunc` adapter to
`Evaluate`. The callback receives the title and hints. A report's
`Conforms()` is the strict review gate, allowing valid expected differences.
See [the D8 comparison](evaluation.md) for the runnable candidates and
measured results. The runtime parser is the only maintained movie parser.
The evaluator's frozen D8 candidates score TV corpora only.

## Fixture format

Each UTF-8 JSON corpus has `schema_version: 1`, a stable corpus `id`, a
`kind` of `movie` or `tv`, and a nonempty `cases` array. Each case has a
stable, corpus-unique lowercase slug `id`, the exact release `title`, and
a `source` from the manifest. `hints` carries optional `search_kind`
(matching the corpus), `kind_hints` (movie and TV in v1), and `entry`. `entry` is absent for a release title, or `path` when
the title is a file path that the parser resolves with folder fallbacks
(Sonarr `ParsePath`, Radarr `ParseMoviePath`); both `/` and `\` separate its
components. In a movie corpus `entry` may also be `folder`: the title is a
folder name parsed in folder mode (Radarr `ParseMovieTitle` with `isDir` set),
where a year-first name is a match. The frozen D8 candidates parse titles only
and leave path and folder cases unsupported. Omit hints for an unhinted case.

A case asserts at least one axis across `structure` and `attributes`. An
omitted expected axis makes no assertion. Explicit JSON `null` asserts
absence. An adapter omits unsupported axes and returns `null` for an
observed absence. Strings compare case-sensitively. Numbering arrays, HDR,
language and hardcoded subtitles are duplicate-free sets. Alternate titles
and editions compare in order. A present empty array is a known empty value.
Adapters normalize their outputs to the agreed vocabulary before scoring.

| Section | Fields and value types |
| --- | --- |
| Shared structure | `title` string, `year` integer, `alternate_titles` string array |
| Movie structure | `secondary_year` and `tmdb_id` integers, `imdb_id` string, `editions` string array |
| TV structure | `seasons`, `episodes` and `absolute_numbers` integer arrays, `air_date` YYYY-MM-DD string, `air_date_part` integer, `full_season`, `multi_season`, `partial_season`, `possible_special` and `special` booleans |
| Attributes | `source`, `modifier`, `codec`, `group` and `hash` strings, `resolution` integer scan lines, `hdr`, `language` and `hardcoded_subs` string arrays, `obfuscated` boolean |
| Language containment | `language_contains` non-empty string array of language codes. Every listed language must be among the observed `language` values and other observed languages are allowed. Adapters never emit it; it is scored against their `language` observation. An expected difference records the observed `language` set |
| Revision | `revision` object with any non-empty subset of integer `real` (at least 0), integer `version` (at least 1) and boolean `is_repack`; a repack at a present version needs version 2 or later. Only the present fields are compared, so `{"version": 2}` asserts the version alone |

The starter vocabularies include `webdl`, `webrip`, `bluray`, `hdtv`,
`dvd`, `cam`, `telesync` for source, `none`, `remux`, `screener` for
modifier, `h264`, `h265`, `av1`, `xvid` for codec, and `hdr10`,
`dolby_vision` for HDR. HDR accepts `hdr10`, `hdr10plus`, `dolby_vision` and `hlg`. Language and
hardcoded subtitle arrays accept ISO 639-1 tags and the explicit `Unknown`
sentinel; `Original` and `Any` are profile policy values, not parsed languages.
Movie years must be 1800–2099. Scalar numeric axes are positive and TV numbering
collections allow zero. The modifier vocabulary is validated. Source
and codec tokens validate their spelling shape, with the complete value sets
still to be agreed. Edition spelling and the order of title and edition lists
are draft contract choices.

An `expected_differences` object can record a reviewed exception on an
asserted axis such as `attributes.revision`. Each entry requires a distinct
`actual` value of the same axis type, a `reason`, and an HTTPS
`upstream_issue` link. V1 accepts GitHub issue URLs with a positive issue
number; an upstream-origin case must link to its own repository. Existence,
relevance and maintainer review remain human checks before approving exceptions.
An exception applies only if the observed value equals
that exact override. If the candidate starts matching the golden value, the
runner flags the entry for removal. The checked-in corpus has no exceptions.

The runner reports structure agreement per case with a structure assertion,
combined agreement per case, and attribute agreement per asserted axis.
Unsupported observations and parser errors remain in their denominators.
Reported matches are exact. Reviewed differences are counted separately.
Findings identify cases and axes, and distinguish unsupported observations,
invalid values, mismatches, stale exceptions and parser errors. Latencies are
nearest-rank p50/p99 wall-clock times over one call per case, including
projection to the corpus shape.

## Provenance and license audit

D5 records Bonnyread's AGPL-3.0 licensing and the conditions for eligible
GPLv3 code. The audit checked the repository notices and the pinned reference
paths below. Redistribution of Arr fixture data still needs file-level
provenance for the test inputs, especially third-party names or datasets
embedded in the tests. The committed corpora contain authored fixtures. The runtime movie parser and
the evaluator carry GPL notices for their Arr-derived rules. The evaluator
also depends on the MIT-licensed stock `rls` library. [Runtime notice](../../internal/domain/releaseparser/arr/movie/NOTICE.arr.md) · [Evaluator notice](../../internal/domain/releaseparser/eval/NOTICE.arr.md)

| Source | Audited reference and treatment |
| --- | --- |
| Sonarr | Pin `a8a82905e7cebad06a8414d84124cd13899abb89`. Root GPLv3 notice present. The parser and fixture directory are the TV structure and attribute reference. [License](https://github.com/Sonarr/Sonarr/blob/a8a82905e7cebad06a8414d84124cd13899abb89/LICENSE.md), [parser](https://github.com/Sonarr/Sonarr/tree/a8a82905e7cebad06a8414d84124cd13899abb89/src/NzbDrone.Core/Parser), [ParserTests](https://github.com/Sonarr/Sonarr/tree/a8a82905e7cebad06a8414d84124cd13899abb89/src/NzbDrone.Core.Test/ParserTests) |
| Radarr | Pin `c90668a520664ad0c91812cfee57c41928ad2148`. Root GPLv3 notice present. The parser and fixture directory are the movie structure and attribute reference. [License](https://github.com/Radarr/Radarr/blob/c90668a520664ad0c91812cfee57c41928ad2148/LICENSE), [parser](https://github.com/Radarr/Radarr/tree/c90668a520664ad0c91812cfee57c41928ad2148/src/NzbDrone.Core/Parser), [ParserTests](https://github.com/Radarr/Radarr/tree/c90668a520664ad0c91812cfee57c41928ad2148/src/NzbDrone.Core.Test/ParserTests) |
| autobrr/rls | `v0.8.1`, the replacement recorded in the pinned autobrr module. The fork has an MIT notice. Its stock parser supplies one exploratory baseline. [License](https://github.com/autobrr/rls/blob/v0.8.1/LICENSE), [autobrr go.mod](https://github.com/autobrr/autobrr/blob/cd78a70bb21b027bd36bdf3c6212710bdc9dd125/go.mod) |
| Dictionarry database | Pin `6266304cb5fef3303710026c812dce80c9380ac2` declares MIT in `pcd.json`, with no complete grant or copyright notice located. Replaying the exact database yields zero `custom_format_tests`. No expressions or data imported. [Pinned audit and reproducible inventory](dictionarry-audit.md) |

The manifest's `schema_version` is also 1. Each source has a stable `id`,
`origin` (`synthetic` or `upstream`), `license` and `description`. For
an upstream source the loader additionally requires an HTTPS `repository`,
a full commit `revision`, the source file `path`, an HTTPS `license_url`,
and a case-level `source_ref` such as an upstream test method and row. Loader
validation checks attribution fields. Import approval still requires checking
the grant, preserving notices and recording extraction coverage and any
excluded rows.

The [Arr extraction audit](arr-audit.md) records pinned fixture coverage, skip
reasons and private local extraction commands. Every skipped Arr row is a
reviewed exception in [arr-exceptions.json](arr-exceptions.json) (IDs, upstream
lines and reasons only), which the floor tests compare with each export. Extracted upstream rows remain
outside the repository; the committed synthetic suite is the redistributable
regression corpus for this review.
