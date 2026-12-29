# Upstream naming test data

- `radarr_upstream.json` adapts test inputs and expected values from Radarr's
  FileNameBuilder tests. The Radarr entries in `presets.json` adapt its
  default naming templates. Copyright (c) Radarr contributors. The JSON files
  record the source paths and commit
  `29ac74d49b54eade79e16171ff59b3caaeaf68fc`. Bonnyread modified these
  adaptations (projection into its test harness and documented divergences) on
  2026-12-15. The Radarr portions remain under [GNU GPL version
  3](licenses/Radarr-GPL-3.0.txt), as provided by [Radarr at that
  commit](https://github.com/Radarr/Radarr/blob/29ac74d49b54eade79e16171ff59b3caaeaf68fc/LICENSE).
  Bonnyread combined the fixtures with its AGPL-3.0 test harness under the
  combination permission in section 13 of both licenses.
- Two Radarr pins are in use. Naming fixtures and the naming code notice use
  `29ac74d49b54eade79e16171ff59b3caaeaf68fc`. The movie release parser, its
  Arr test extractor and `submodules/radarr` use
  `c90668a520664ad0c91812cfee57c41928ad2148` (see
  `internal/domain/releaseparser/arr/movie/NOTICE.arr.md`). They were recorded
  independently when each suite was ported. Both are kept as recorded; the
  licence files are identical at both commits.
- The TRaSH entries in `presets.json` adapt naming templates and examples
  from TRaSH-Guides at commit `f5fd613347f6666fa55912f5863b6205161dd442`.
  Copyright (c) 2021 TRaSH. The [MIT license and copyright notice](licenses/TRaSH-Guides-MIT.txt)
  are preserved from the [upstream commit](https://github.com/TRaSH-Guides/Guides/blob/f5fd613347f6666fa55912f5863b6205161dd442/LICENSE).
