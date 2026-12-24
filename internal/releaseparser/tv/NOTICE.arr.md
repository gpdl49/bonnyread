# Sonarr parser rule adaptations

`rules.go`, `parse.go`, `quality.go` and `language.go` contain the TV
runtime's Go/regexp2 adaptation of the pinned Sonarr parser (2026-12-23).
They port the ordered `Parser.ReportTitleRegex` cascade with the
`ParseTitle`, `ParseMatchCollection` and title-information logic, the
`ParserCommon` pre-substitutions and website clean-ups, the hashed-release
rejections, the `QualityParser` decision tree with the `Quality`,
`QualityFinder` and `MediaFileExtensions` tables it reaches, the
`ReleaseGroupParser`, and `LanguageParser.ParseLanguages`. Bonnyread
projects the results into its release vocabulary in Go. Sonarr's quality
bracket check before matching is approximated by a fixed token list, and
languages without an ISO 639-1 code fold into the nearest code or are
dropped (see `ParseLanguages`). `path.go` adapts `Parser.ParsePath` with its
path pre-substitution, season-folder and bare-episode rules (2026-12-24).

`single_episode.go`, `daily_episode.go` and `coverage.go` are Bonnyread's
own matchers and are not derived from Sonarr.

- Sonarr at `a8a82905e7cebad06a8414d84124cd13899abb89`.
  Copyright (C) 2014–2017 Mark McDowall, Keivan Beigi, Taloth Saldono and contributors.
  Copyright (C) 2010–2014 Mark McDowall, Keivan Beigi and contributors.
  GPL-3.0-or-later. See the pinned
  [copyright notice](https://github.com/Sonarr/Sonarr/blob/a8a82905e7cebad06a8414d84124cd13899abb89/COPYRIGHT.md)
  and [parser sources](https://github.com/Sonarr/Sonarr/tree/a8a82905e7cebad06a8414d84124cd13899abb89/src/NzbDrone.Core/Parser).

The adaptation uses GPL version 3. The full license is in
[LICENSE.arr](LICENSE.arr). The Sonarr code is distributed without warranty
under GPLv3. The upstream source directories include the original parser
files and git history for individual contributors.
