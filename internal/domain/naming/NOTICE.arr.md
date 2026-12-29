# Arr naming expressions

`tokens.go` contains Go `regexp` adaptations dated 2026-12-15 of Radarr
`FileNameBuilder` helpers from the naming pin below. The title-article pattern
(`TitlePrefixRegex`) and the edition tag ordinal and acronym patterns are
adapted from that source with Bonnyread's documented naming divergences (see
`SPEC.md`).

- Radarr at `29ac74d49b54eade79e16171ff59b3caaeaf68fc`.
  Copyright (c) Radarr contributors, as recorded in the pinned LICENSE and
  README. GPL-3.0-only. See the pinned
  [license](https://github.com/Radarr/Radarr/blob/29ac74d49b54eade79e16171ff59b3caaeaf68fc/LICENSE)
  and [Organizer sources](https://github.com/Radarr/Radarr/tree/29ac74d49b54eade79e16171ff59b3caaeaf68fc/src/NzbDrone.Core/Organizer).

This pin matches `internal/domain/naming/testdata`. The movie release parser and
`submodules/radarr` use a different Radarr pin
(`c90668a520664ad0c91812cfee57c41928ad2148`; see
`internal/domain/releaseparser/arr/movie/NOTICE.arr.md`). The two were recorded
independently, and the licence files are identical at both commits.

The adaptation uses GPL version 3. The full license text is in
[`../releaseparser/movie/LICENSE.arr`](../../releaseparser/movie/LICENSE.arr). The
Arr code is distributed without warranty under GPLv3.

## Sonarr naming

`tv_groups.go` adapts the episode-number group and range logic from Sonarr's
`FileNameBuilder.cs`. `tv_tokens.go` adapts the series year, multipart episode
title and title-list shortening behavior from the same file.
`scripts/fetch-sonarr-naming` and `scripts/sonarr_naming_extract.py` project
cases from Sonarr's pinned organizer tests, default configuration, quality
definitions and ISO language mappings, including the language aliases in
`FileNameBuilder.cs`. The MediaInfo projection uses the codec and dynamic range
conventions in `src/NzbDrone.Core/MediaFiles/MediaInfo/MediaInfoFormatter.cs`.
The manifest lists the sources the fetcher verifies.
These adaptations are licensed under GPL-3.0-or-later.

- Sonarr at `a8a82905e7cebad06a8414d84124cd13899abb89`. Copyright (C) 2014–2017
  Mark McDowall, Keivan Beigi, Taloth Saldono and contributors. Copyright (C)
  2010–2014 Mark McDowall, Keivan Beigi and contributors. See
  [COPYRIGHT.md](https://github.com/Sonarr/Sonarr/blob/a8a82905e7cebad06a8414d84124cd13899abb89/COPYRIGHT.md),
  [LICENSE.md](https://github.com/Sonarr/Sonarr/blob/a8a82905e7cebad06a8414d84124cd13899abb89/LICENSE.md),
  the [organizer implementation](https://github.com/Sonarr/Sonarr/tree/a8a82905e7cebad06a8414d84124cd13899abb89/src/NzbDrone.Core/Organizer)
  and the [organizer tests](https://github.com/Sonarr/Sonarr/tree/a8a82905e7cebad06a8414d84124cd13899abb89/src/NzbDrone.Core.Test/OrganizerTests).

The GPL version 3 text is included in
[`../releaseparser/movie/LICENSE.arr`](../../releaseparser/movie/LICENSE.arr).
The Sonarr adaptations are distributed without warranty. D24 keeps the Sonarr
test inputs and expectations out of the repository and distribution artifacts.
