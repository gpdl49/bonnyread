# Movie naming: spec reconciliation

How `internal/domain/naming` stands against IMP-059 to IMP-068 (`docs/spec/06-import.md`),
`docs/design/import.md` §3.4, and Radarr's `FileNameBuilder`. The contract itself
is the package comment in `doc.go`.

Evidence, all under `testdata/`:

| File | What it holds | Result |
|---|---|---|
| `presets.json` | 26 published presets (TRaSH-Guides and Radarr defaults), 60 examples, commits recorded | all validate with no issue; each example renders its expected path (the publisher's example plus the extension, where one is given) |
| `radarr_upstream.json` | 323 cases ported from Radarr's `FileNameBuilder` test tables at `29ac74d` (GPL-3.0), 14 upstream tests skipped with reasons | 319 match Radarr; 4 are deliberate (`divergences_test.go`) |
| `render.json`, `validate.json` | 261 render and 82 validate contract cases, written without sight of the implementation | all pass |

The [fixture notices](testdata/NOTICE.md) identify upstream licenses and their accompanying license texts. The Dictionarry naming comparison stays outside the distributed fixtures pending verification of its license notice.

Upstream results are compared with `…` read as `...` (see "Ellipsis" below).

## Status per requirement

| Req | Status | Notes |
|---|---|---|
| IMP-059 one pure engine | Met for movies | `Render(template, Context)`. `Context` adds the slot, options and the extension to the spec's signature. |
| IMP-060 grammar | Extended | See "Grammar". Fuzzed (`FuzzRender`); Radarr's suite ported, Sonarr TV coverage is recorded below. |
| IMP-061 rendering | Met with the changes below | |
| IMP-062 colon modes | Met | All six. Radarr has no `custom`; `ValidateOptions` bounds it. |
| IMP-063 range styles | Not applicable to movies | |
| IMP-064 slots | Movie only | `container_folder`, `file`. |
| IMP-065 TokenDef | Met, narrowed | Values are strings, not a typed `Value`. Aliases are supported but none is needed: lookup already ignores case and separators. |
| IMP-066 token sets | Movie set complete except `{Slot Name}` | OPN-124 is still open. |
| IMP-067 schemes | Movie built-in fallback | DOM-044's stored overrides and preset import are follow-up work. |
| IMP-068 rename plans | Follow-up | Movie import uses the renderer to plan a new placement. |

## Grammar (IMP-060)

The spec's EBNF is Sonarr's. Published movie presets need three things it lacks.
All three are how Radarr's `TitleRegex` reads them.

1. **Braces are affix characters.** `{{Edition Tags}}` is the edition in braces and
   disappears with it. Seven TRaSH file presets use this. The `{{` and `}}` escapes
   still apply wherever no token matches.
2. **Wrappers.** `{imdb-{ImdbId}}`, `{tmdb-{TmdbId}}` and `{edition-{Edition Tags}}`
   render `{label-VALUE}` and nothing when the value is empty. Radarr hides only the
   `imdb`, `imdbid` and `edition` wrappers, and prints `{tmdb-0}` for a missing TMDb
   id; here any label is hidden.
3. **`|` in arguments**, for translation fallback (`{Movie Title:JP|FR}`).

Kept from the spec where Radarr differs: names may have more than two words, and
`[ ,a-z0-9+-]` otherwise bounds arguments.

Proposed spec change: add the wrapper production and the brace affixes to IMP-060
for kinds whose presets use them, and say that a token match wins over an escape.

## Rendering (IMP-061)

| Rule | Spec | Here | Why |
|---|---|---|---|
| 1 unknown token | literal, warning | same | Radarr renders it empty. |
| 3 `:N` | N characters with an ellipsis | N includes three characters for the mark, as in Radarr; the mark is `…` | See "Ellipsis". |
| 3 `:-N` | OPN-123 | keeps the end of the value and prefixes `…` | Sonarr's tests confirm the direction and three-character allowance. |
| 3 `:EN+DE`, `:-EN` | language filter | same; the trailing `+` wildcard of Radarr is not supported | One upstream case. |
| 3 `:Name` | selects a custom format | `{Custom Format:Name}`; `{Custom Formats:A,B}` and `:-A,B` filter the list | As Radarr. |
| 3 `:DE` | selects a translation | reads `Movie.TitleTranslations`; falls back to the title | As Radarr. |
| 4, 5 separator, case | separator then case | case then separator, both before sanitising | Radarr's order. `{Movie.Title}` on "CSI: Vegas" is `CSI-.Vegas`. |
| 7 clean-up order | colon and illegal characters after collapsing | per value, before collapsing | Rule 8 needs values sanitised before they are joined; Radarr does the same. Proposed: reorder rule 7. |
| 7 empty brackets | removed | `()` and `[]` removed, `{}` kept | Radarr removes none. `{}` can be a wrapper's remains. |
| 7 trimming | leading and trailing separators | spaces and dots always; `-` and `_` only from template text | Otherwise `{Movie TitleFirstCharacter}` loses its `_` and the folder level with it. Radarr trims trailing separators on files and spaces and dots on folders. |
| 7 reserved names | escape | `_` replaces the dot after the name (`Con_Game`, as Radarr) or is appended (`CON_`) | Wider list than Radarr: bare names, COM0, LPT0, CONIN$, CONOUT$, superscript digits. |
| 7 255 bytes | shorten the longest truncatable token, then cut | same, no mark on the shortened value | Radarr has no limit. |
| 8 `/` | separates components | `\` in a template separates too; Validate warns | Radarr splits on both. A `\` in a value never separates. |

Beyond the spec, for safety: literal text is sanitised like values; invalid UTF-8,
control and format characters are deleted; text is normalised to NFC; a path fails
(empty, with `empty_path`) instead of losing a level when a component holding a
title, or the last component of a file template, comes out empty, when a title has
to be cut to nothing, or when the extension is invalid.

### Ellipsis

Radarr marks a cut with `...`, protected from clean-up, so a name can end in dots
(its own test expects the folder `The Fantastic...`). Windows and SMB drop trailing
dots, so the stored path would not match the disk. Render writes `…` (U+2026) in the
same position. This is the one systematic difference from Radarr's output.

### Negative truncation (OPN-123)

At Sonarr commit `a8a82905e7cebad06a8414d84124cd13899abb89`,
`TruncatedSeriesTitleFixture.should_truncate_series_title` expects `:-13` to
leave the last ten characters and `TruncatedReleaseGroupFixture.should_truncate_from_from_end`
expects `:-17` to leave the last fourteen. Both prepend three dots. Bonnyread
uses the same direction and budget with the ellipsis described above. These
tests settle the behavior for the shared spec update.
[Sonarr series title test](https://github.com/Sonarr/Sonarr/blob/a8a82905e7cebad06a8414d84124cd13899abb89/src/NzbDrone.Core.Test/OrganizerTests/FileNameBuilderTests/TruncatedSeriesTitleFixture.cs),
[Sonarr release group test](https://github.com/Sonarr/Sonarr/blob/a8a82905e7cebad06a8414d84124cd13899abb89/src/NzbDrone.Core.Test/OrganizerTests/FileNameBuilderTests/TruncatedReleaseGroupFixture.cs).

## Tokens (IMP-065, IMP-066)

Radarr's movie tokens are all present with its semantics, checked by the upstream
tables: the title forms, `TitleFirstCharacter`, original title, collection forms,
certification, year, ids, edition (with Radarr's casing), quality (Full, Title,
Proper, Real), release group, custom formats, original title and file name, and
the `MediaInfo` family.

Differences:

- **Release group.** Radarr writes `Radarr` when the group is missing and the token
  has no affixes. Render writes nothing.
- **Diacritics.** Removed by Unicode decomposition plus a short list of ligatures.
  Radarr uses a library; the upstream cases agree, other letters may not.
- **MediaInfo.** The caller supplies display strings (`x264`, `DTS`, `5.1`,
  `DV HDR10`, two-letter language codes). Radarr's codec and language mapping is not
  here.
- **`{Slot Name}`** (OPN-124) is not defined.

## Validation

Not in the spec; taken from Radarr's `FileNameValidation`: a folder template needs a
movie title token; a file template needs a title token and the year, or the
original title or file name. Custom formats are rejected in folders (IMP-065);
Radarr renders them empty there.

Proposed spec change: add this as a requirement, or say that identity is a slot or
root-level check (design/library.md Invariant P).

## Built-in movie import scheme

`RenderBuiltInMovie` supplies the last fallback in DOM-044. It renders
`{Movie Title} ({Release Year})` for the folder and the file stem. The importer
supplies the title and year from the catalog and the lowercased extension from
the selected regular video payload. Release names and payload stems do not
contribute to the destination.

The built-in keeps the prior spelling byte-for-byte, including punctuation,
spacing and decomposed Unicode. It keeps rejecting title slashes and explicitly
rejects backslashes, which were legal filename bytes on POSIX. A title with
invalid UTF-8 or NUL, missing title or year, or a component beyond 255 bytes
also fails planning. The built-in does not silently clean or shorten a title
into a different path. The portable cleaning rules above apply to regular
templates.

The app stores the root-relative path in `Download.LibraryPath` with the source
fingerprint and queues placement in the same transaction. Retries reuse that
journal. Placement verifies the writable root with rooted filesystem operations,
compares existing names using Unicode normalization and case folding, and checks
recorded `MediaFile` paths in the same root even when the file is missing. An
exact unrecorded file with the journaled fingerprint is accepted for recovery
after publication. Files with a different fingerprint and names with a different
spelling are conflicts. Publication uses a no-overwrite link. On a case-sensitive
filesystem an external writer can still create a differently spelled alias
concurrently with publication. Adopted slots remain read-only.

## Follow-up

- Store schemes and resolve TitleSlot, SlotDefinition and root defaults before
  the built-in (DOM-044, IMP-067). Import presets into schemes using `Validate`
  and `ValidateOptions` and map Radarr's `colonReplacementFormat` to `ColonMode`.
- Supply translations, custom formats enabled for renaming, MediaInfo, edition,
  and rename-off behavior when those settings become available. Decide how to
  render multi-part subtitle suffixes and bound total path length for longer
  templates.
- Build rename plans, metadata-triggered rename previews and sample output for
  the UI (IMP-068).
- Add the other kinds and qualify them against their upstream tests (IMP-063,
  IMP-064).

## TV naming and the Sonarr conformance lane

The shared renderer selects the TV token set when `Context.TV` is present.
`RenderTVFile` selects the standard, daily or anime format from the canonical
episode order. `RenderTVPath` adds the series folder and, when enabled by the
caller, the season or specials folder. `ValidateTV` applies the TV slot rules.
Episode dates are provider calendar dates. Numbering and folder placement
use the first canonical season, including for files that span seasons.

`tv_test.go` contains Bonnyread-authored TV cases that run without a fixture
fetch. The `sonarr-naming` CI job verifies and projects the pinned `FileNameBuilderTests`
directory plus `BuildFilePathFixture`, `CleanFilenameFixture`, `GetSeasonFolderFixture`
and `GetSeriesFolderFixture`. It checks the pin, every source hash and the
373-case inventory before it runs the Go test. The job's diagnostics contain
test identifiers and counts. The job removes its fixture directory after use.

For a local run, execute `./scripts/fetch-sonarr-naming` and set
`BONNYREAD_SONARR_NAMING_CASES` to the printed JSON path when running
`go test -count=1 -run '^TestSonarrUpstream$' -v ./internal/domain/naming`. The fetcher
can reuse a checkout containing the pin with `--source`. Remove the printed
path's temporary directory after running the test. Ordinary offline runs
report a single suite skip when the environment variable is absent.

The [exception list](../../../scripts/sonarr-naming-exceptions.json) records
deliberate differences in rendering and caller behavior, plus two ID fixtures
that rely on implicit NBuilder values. Each entry names the source method and,
for a parameterized method, its one-based source order. The
[pending inventory](../../../scripts/sonarr-naming-pending.json) is empty and a
pending case fails the CI lane. Sonarr marks
`FileNameBuilderFixture.should_remove_duplicate_non_word_characters` with NUnit
`Ignore`. The test counts it as the upstream skip. IMP-060's TV gate requires
the pinned CI suite to pass with the exceptions and the upstream skip accounted
for under D24.
