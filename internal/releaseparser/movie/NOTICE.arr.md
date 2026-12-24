# Arr parser rule adaptations

`rules.go` and `quality.go` contain the movie runtime’s Go/regexp2 adaptation (2026-12-14, quality port 2026-12-23).
Bonnyread selects and combines rules from the following pinned sources, with
bounded branches and Go-side projection into its release vocabulary. The
Radarr movie structure, edition, identifier and hashed-release rules are
adapted from `Parser.cs`. `quality.go` ports the pinned Radarr
`QualityParser` decision tree, `MediaFileExtensions` table and the
`QualityFinder` cases it reaches. The revision rules in `rules.go` and
`revisionOf` in `attributes.go` adapt the pinned `ParseQualityModifiers`
(2026-12-23). It evaluates `BRDISKRegex` as an equivalent
sequence of linear scans. The release-group exception lists follow the pinned
`ReleaseGroupParser`. The remaining attribute rules build on the evaluator’s
limited port of the pinned `LanguageParser` and `ReleaseGroupParser`. The
language rule adds the pinned Radarr `LanguageParser` names and tags for
Persian through Georgian (2026-12-24). `Release.Rejected` follows the
pinned `ParseMovieTitle` null result: the `ValidateBeforeParsing` checks
and whether a title rule matched (2026-12-24). `path.go` adapts
`ParseMoviePath` (2026-12-24); folder mode accepts the runtime's year-first
fallback in place of Radarr's folder rule. `ParseFolder` exposes that folder
mode for `ParseMovieTitle` with `isDir` set (2026-12-24). The same change adds
the pinned `LanguageParser` dubbed tags, Catalan spellings, VIE, KOR, counted
Ukrainian tracks and the case-sensitive EN and ES tags, the
`ReleaseGroupParser` exclusion of a language tag with a second part, and
`ParseMovieTitle`'s normal year rule for a year that opens a bracket.

- Sonarr at `a8a82905e7cebad06a8414d84124cd13899abb89`.
  Copyright (C) 2014–2017 Mark McDowall, Keivan Beigi, Taloth Saldono and contributors.
  Copyright (C) 2010–2014 Mark McDowall, Keivan Beigi and contributors.
  GPL-3.0-or-later. See the pinned
  [copyright notice](https://github.com/Sonarr/Sonarr/blob/a8a82905e7cebad06a8414d84124cd13899abb89/COPYRIGHT.md)
  and [parser sources](https://github.com/Sonarr/Sonarr/tree/a8a82905e7cebad06a8414d84124cd13899abb89/src/NzbDrone.Core/Parser).
- Radarr at `c90668a520664ad0c91812cfee57c41928ad2148`.
  Copyright 2010–2025, as recorded in the pinned README. GPL-3.0-only.
  See the pinned
  [notice](https://github.com/Radarr/Radarr/blob/c90668a520664ad0c91812cfee57c41928ad2148/README.md#license)
  and [parser sources](https://github.com/Radarr/Radarr/tree/c90668a520664ad0c91812cfee57c41928ad2148/src/NzbDrone.Core/Parser).

The adaptation uses GPL version 3. The full license is in
[LICENSE.arr](LICENSE.arr). The Arr code is distributed without warranty
under GPLv3. The upstream source directories include the original
QualityParser, LanguageParser and ReleaseGroupParser files and git history
for individual contributors.
