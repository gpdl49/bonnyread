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

This pin matches `internal/naming/testdata`. The movie release parser and
`submodules/radarr` use a different Radarr pin
(`c90668a520664ad0c91812cfee57c41928ad2148`; see
`internal/releaseparser/movie/NOTICE.arr.md`). The two were recorded
independently, and the licence files are identical at both commits.

The adaptation uses GPL version 3. The full license text is in
[`../releaseparser/movie/LICENSE.arr`](../releaseparser/movie/LICENSE.arr). The
Arr code is distributed without warranty under GPLv3.