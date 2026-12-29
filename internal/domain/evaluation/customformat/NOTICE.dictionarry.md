# Dictionarry conformance data

`scripts/fetch-dictionarry` fetches the sources below at pinned commits and checks each fetched file against the SHA-256 manifest (D24). `scripts/run-dictionarry` builds and runs the test driver in a disposable directory outside the worktree. Test logs contain identifiers and counts. The [checked list](../../../../scripts/dictionarry-differences.json) contains identifiers, observation flags and comparison results.

| Source | Repository | Pin | Licence evidence at the pin |
| --- | --- | --- | --- |
| PCD database v2 (`ops/`, `pcd.json`) | [Dictionarry-Hub/database](https://github.com/Dictionarry-Hub/database) | `09ab7b574e64b7ccc297a9207b9082042f798576` | `pcd.json` declares MIT and names the Dictionarry Team as authors. |
| PCD schema 1.1.0 (`ops/`, `LICENSE.txt`) | [Dictionarry-Hub/schema](https://github.com/Dictionarry-Hub/schema) | `e1c2bd73d7003f254ad135eeefbbed7b47f095b1` | `LICENSE.txt` declares MIT, copyright 2025 Dictionarry. |
| Profilarr 2.3.1 parser, client, entity-testing route and evaluator | [Dictionarry-Hub/profilarr](https://github.com/Dictionarry-Hub/profilarr) | `0583ee157985e8d69cb05f6047a3c4dda9f03b33` | `LICENSE` contains AGPL-3.0. |

The committed test code calls the fetched Profilarr code locally. Sample release titles, upstream source and the temporary test executables are excluded from committed files, CI artifacts and distribution images. Redistribution is subject to D5, D24 and RDM-020. The conformance pins are independent of the product's network-linked database.
