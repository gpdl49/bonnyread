# Audit baseline

Captured on 2026-12-12 before audit edits.

Bonnyread HEAD and local `origin/main` both resolved to `72032133bcbbd3bc44f1cdb2be35ac27e294c669`. The local tracking ref records the last fetched state.

The index already contained the NZBFast gitlink and its `.gitmodules` entry. The existing README, decision log and four analysis edits were unstaged. The plan, NZBFast analysis and integration design, and four NZBFast review notes were untracked.

```text
M  .gitmodules
 M README.md
 M docs/analysis/autobrr.md
 M docs/analysis/cleanuparr.md
 M docs/analysis/prowlarr.md
 M docs/analysis/unpackerr.md
 M docs/decisions.md
A  submodules/nzbfast
?? docs/analysis/nzbfast-reviews/ecosystem.md
?? docs/analysis/nzbfast-reviews/lidarr-bookshelf-whisparr.md
?? docs/analysis/nzbfast-reviews/sonarr-radarr.md
?? docs/analysis/nzbfast-reviews/spec-impact.md
?? docs/analysis/nzbfast.md
?? docs/design/nzbfast-integration.md
?? docs/project-plan.md
```

## Reference commits

| Reference | Revision |
| --- | --- |
| autobrr | `cd78a70bb21b027bd36bdf3c6212710bdc9dd125` |
| bazarr | `5dedccf28966f91ed69a75f09cd54584b038d673` |
| bookshelf | `3ac41f7e31427684a37138e8e539b7e6c7b73869` |
| cleanuparr | `2998442db658a050e49a1ef2ebfb3d3c733a7019` |
| jackett | `6556904965ddbb894fb897dda85403b17c21f6e8` |
| kapowarr | `c191dda6617929c81292483a8cc07f631111dae2` |
| lidarr | `da7b4dfb1a9e7e1d6625c2dbc3fff96971ab26bd` |
| nzbfast | `370da775361e29a9fb0d490f4750df899ea56c92` |
| profilarr | `7fec444c1dc660b261b72c55a685b9e8f6957ea6` |
| prowlarr | `12c327808314a7cae1b7301935ee10cabc19609f` |
| radarr | `c90668a520664ad0c91812cfee57c41928ad2148` |
| recyclarr | `eadd0ce76e66196423e5021d604f8ee45ba51f02` |
| seerr | `4fd0da04e355f8b376f357246258ea7bdabdd3e5` |
| sonarr | `a8a82905e7cebad06a8414d84124cd13899abb89` |
| unpackerr | `c88fb41850cd8b625639e4d3fd54120e13badfa6` |
| whisparr | `c55fdc66a410ad94f2d09261ed2fbb5e00dbc8c0` |
| whisparr-eros | `a99b7b5e0e94ca1f77853a87ca4fd47c10154865` |

## Reproducing the working tree

Start at the Bonnyread commit above. The thread artifact `bonnyread-audit-baseline-2026-12-12` contains separate binary-capable index and worktree patches and an archive of the untracked documents. Apply the staged patch to the index and working tree, then the unstaged patch to the working tree. Restore the untracked documents and use the recorded gitlinks for the reference checkouts. Replaying both patches and the untracked archive in a fresh checkout reproduced the original porcelain status exactly.

| Untracked document | SHA-256 |
| --- | --- |
| `docs/analysis/nzbfast-reviews/ecosystem.md` | `d63b5f2bad2268d136f117e4f663c41dd1d05e9234cf8b268d6ff4f31ef1ef4b` |
| `docs/analysis/nzbfast-reviews/lidarr-bookshelf-whisparr.md` | `1a3591c4bb2bd1ece7bba76dbf3fe76842c567b898b7d57e02289a2e2045a681` |
| `docs/analysis/nzbfast-reviews/sonarr-radarr.md` | `b5e9ba5410c1a4b9b462795b85fb6540590b6d253917b15b1c24a198f72c25d8` |
| `docs/analysis/nzbfast-reviews/spec-impact.md` | `f648138b373e91177c41fdb8cb4775b927b2143a0b657f5facf779a7bb7f9c37` |
| `docs/analysis/nzbfast.md` | `d91e179e5be04e8855ce61e63ffa8cbc893c27833ac6ed70f07a1801d75dea1d` |
| `docs/design/nzbfast-integration.md` | `0de2aaa4f5610afeaf3c82e4110914c365547e8aea71b4dfd519747fae1a4aad` |
| `docs/project-plan.md` | `2d0e67abdf389a7cdff0cd3a923a93bd980af7ca13686ee114e108c17eeb27a3` |

| Snapshot artifact | SHA-256 |
| --- | --- |
| `staged.patch` | `327dc9011ff5720d0af39eb1d42a3fcbcc1a3bceee32dcb10a0a8b351edaf42d` |
| `status.txt` | `587c3d51e168cb6a7227571a3644d6b0807b4670c04cfba7d12e55646f475dbb` |
| `submodules.txt` | `2c2ec7f6365a80d97204291de7c5f92360b5ef330cf067408ac47f7fa693dfbe` |
| `unstaged.patch` | `c22a15181b9c4f4a9bacce3fca96e7c297506660b560a39c9ffdde003a37b842` |
| `untracked-documents.tar.gz` | `4eab96e7cd3f824f0a5f280ee150bae7ab36e465bb9d2f19aa0b6526f6db6294` |
