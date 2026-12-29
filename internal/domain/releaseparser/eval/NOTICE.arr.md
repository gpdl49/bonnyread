# Arr parser rule adaptations

`rules.go` contains a limited Go/regexp2 adaptation dated 2026-12-14.
Bonnyread selects and combines rules from the following pinned sources, with
simplified branches and Go-side projection into its corpus vocabulary.
`cascade.go` and `attributes.go` apply these rules. The adaptation is frozen
with the D8 comparison and runs only for TV corpora. The maintained movie
parser, with its own notice, is in `internal/domain/releaseparser/arr/movie`.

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
