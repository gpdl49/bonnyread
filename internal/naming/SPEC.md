# Movie naming: spec reconciliation

How `internal/naming` stands against IMP-059 to IMP-066 (`docs/spec/06-import.md`),
`docs/design/import.md` §3.4, and Radarr's `FileNameBuilder`. The contract itself
is the package comment in `doc.go`.

Evidence, all under `testdata/`:

| File | What it holds | Result |
|---|---|---|
| `presets.json` | 26 published presets (TRaSH-Guides and Radarr defaults), 60 examples, commits recorded | all validate with no issue; each example renders its expected path (the publisher's example plus the extension, where one is given) |
| `radarr_upstream.json` | 323 cases ported from Radarr's `FileNameBuilder` test tables at `29ac74d` (GPL-3.0), 14 upstream tests skipped with reasons | 319 match Radarr; 4 are deliberate (`divergences_test.go`) |

The [fixture notices](testdata/NOTICE.md) identify upstream licenses and their accompanying license texts. The Dictionarry naming comparison stays outside the distributed fixtures pending verification of its license notice.
| `render.json`, `validate.json` | 261 render and 82 validate contract cases, written without sight of the implementation | all pass |

Upstream results are compared with `…` read as `...` (see "Ellipsis" below).

## Status per requirement

| Req | Status | Notes |
|---|---|---|
| IMP-059 one pure engine | Met for movies | `Render(template, Context)`. `Context` adds the slot, options and the extension to the spec's signature. |
| IMP-060 grammar | Extended | See "Grammar". Fuzzed (`FuzzRender`); Radarr's suite ported, Sonarr's is not. |
| IMP-061 rendering | Met with the changes below | |
| IMP-062 colon modes | Met | All six. Radarr has no `custom`; `ValidateOptions` bounds it. |
| IMP-063 range styles | Not applicable to movies | |
| IMP-064 slots | Movie only | `container_folder`, `file`. |
| IMP-065 TokenDef | Met, narrowed | Values are strings, not a typed `Value`. Aliases are supported but none is needed: lookup already ignores case and separators. |
| IMP-066 token sets | Movie set complete except `{Slot Name}` | OPN-124 is still open. |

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
| 3 `:-N` | open (OPN-123) | keeps the end, as Radarr's tests show | Proposed: close OPN-123 with this. |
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

## What integration still has to supply

These are outside a pure renderer.

1. **Schemes and options** (IMP-067): storage, resolution order, preset import.
   Importers should run `Validate` and `ValidateOptions` and map Radarr's
   `colonReplacementFormat` names to `ColonMode`.
2. **Context values**: translations, the custom formats that have "include when
   renaming" set, MediaInfo display strings, the edition, the extension (one
   suffix of 1 to 16 letters or digits; subtitle suffixes such as `.en.srt` need a
   decision), and rename-off behaviour (Radarr then uses the original title).
3. **Path checks**: joining to the root, total path length, case-insensitive and
   normalisation collisions between two rendered paths, and what to do with an
   empty path.
4. **Rename plans** (IMP-068) and sample output for the UI.
5. **Other kinds** (IMP-063, IMP-064) and Sonarr's test suite.
6. **go.mod**: `golang.org/x/text` moved from an indirect to a direct requirement,
   same version.
