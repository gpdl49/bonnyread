# Dictionarry custom-format audit

Audited 2026-12-14 against Bonnyread base
`4a7771f03159a87d4a5adbd037ef8da26ecab4e3`. This is provenance and feasibility
evidence for OPN-019, not a custom-format conformance result. No upstream
release titles, fixture rows, descriptions, or expressions are included here.
Machine-readable pins and object identities are in
[dictionarry-provenance.json](dictionarry-provenance.json), a separate audit
record, not a fixture source accepted by `LoadProvenance`.

## Result

The exact database pin has **zero `custom_format_tests` rows** after successful
replay. Its 357 SQL files contain no reference to that table. Agreement is
**unmeasured / no reference cases**, never 100% or a passing empty suite.
OPN-019 and EVL-016 remain open for Dictionarry agreement regardless of the
licensing disposition.

The earlier statement that this pin has no MIT notice needs qualification:
[`pcd.json`](https://github.com/Dictionarry-Hub/database/blob/6266304cb5fef3303710026c812dce80c9380ac2/pcd.json#L17)
explicitly declares `license: MIT` and identifies the Dictionarry Team as
its authors. No root or nested license, copying, notice, or copyright file
exists at this pin, and neither the README nor SQL files supplies the MIT
permission text or copyright notice. This is an incomplete notice record,
not evidence that the publisher declared no license. The metadata is positive
evidence of MIT intent; this audit does not determine whether it alone
establishes sufficient distribution rights. Preserve this distinction when
reviewing the existing snapshot blocker. Do not manufacture a database notice
from a different repository. Before importing substantial data or expressions,
resolve the applicable grant, required notice, and any third-party provenance
under D5's release review. No upstream contact was made in this audit.

## Source separation

| Repository and pin | Evidence and scope |
| --- | --- |
| [Dictionarry database](https://github.com/Dictionarry-Hub/database/tree/6266304cb5fef3303710026c812dce80c9380ac2), `6266304cb5fef3303710026c812dce80c9380ac2` (2026-09-27) | Exact resolution of historical `6266304`. README describes database use and links support; it grants no rights. `pcd.json` declares MIT, version 2.0.0, and schema dependency 1.1.0. Its repository metadata points to `Dictionarry-Hub/db`, while this audited Git source is `Dictionarry-Hub/database`. No separate file-level grants found. |
| [Dictionarry schema 1.1.0](https://github.com/Dictionarry-Hub/schema/tree/e1c2bd73d7003f254ad135eeefbbed7b47f095b1), `e1c2bd73d7003f254ad135eeefbbed7b47f095b1` | `LICENSE.txt` contains MIT permission and a 2025 Dictionarry copyright notice. Covers this repository's schema; does not supply missing database notices or title provenance. Four schema operations replayed. |
| [Profilarr application](https://github.com/Dictionarry-Hub/profilarr/tree/7fec444c1dc660b261b72c55a685b9e8f6957ea6), `7fec444c1dc660b261b72c55a685b9e8f6957ea6` | Bonnyread's pinned submodule commit. Root `LICENSE` contains AGPL-3.0 text. Application evaluator and test readers establish implementation semantics, not a license for database content. D5 permits the relevant AGPL code route subject to notices and provenance. |
| [TRaSH PCD](https://github.com/Dictionarry-Hub/trash-pcd/tree/e27df1e968ee881c3ef8e88c0b8155ec608f82c5), `e27df1e968ee881c3ef8e88c0b8155ec608f82c5` | Separately resolved audit checkout, not the historical Dictionarry data pin. Root `LICENSE` contains MIT permission and a 2021 TRaSH copyright notice. This notice belongs to the port repository; it neither covers the Dictionarry database nor establishes all rights of the separate TRaSH-Guides repository. No TRaSH fixtures or expressions were imported or evaluated. |

The notice search covered all tracked files, including `.github`, README,
manifest, and every SQL operation; occurrences of ordinary words such as
“terms” or “licensed” in media descriptions were not grants. Full Git objects
make this negative result reproducible without relying on a moving branch.

## Replayed inventory and test contract

Replay used Python's standard-library SQLite in memory, foreign keys enabled,
all four schema operations followed by all 357 database operations, each sorted
by its numeric filename prefix. Every operation succeeded and
`PRAGMA foreign_key_check` returned no violations.

| Inventory | Count |
| --- | ---: |
| Regular-expression rows | 619 |
| Distinct pattern strings | 618 |
| Custom formats | 263 |
| Conditions | 1,899 |
| Custom-format tests | 0 |
| Formats with tests | 0 |
| Database operation files mentioning `custom_format_tests` | 0 |

These counts describe the final relational state, not runnable fixture counts
or engine agreement. The historical 615-pattern figure is not reproduced by
this full replay; do not substitute it for this inventory or infer a current
RE2/regexp2 compile share. This audit did not compile patterns or run candidates.

The schema's `ops/0.schema.sql:312-322` defines test identity as
`(custom_format_name, title, type)`, with `type` documented as movie or series,
`should_match` an integer documented as 1/0, and optional description. Those
values are documented conventions, not SQL CHECK constraints. The format name
is a foreign key with cascading rename/delete. Profilarr's test reader projects
those fields and maps `should_match == 1` to a boolean. A future extractor must
validate type and boolean values and retain the composite identity and exact
source revision; schema capability alone does not establish fixture presence.

## Technical feasibility and acceptance limits

A private local evaluator is technically feasible without a running Arr or
Profilarr service: replay the pinned SQL into disposable SQLite, obtain each
candidate's attributes, match patterns, and evaluate complete CF conditions.
The inspected Profilarr implementation uses .NET regular expressions with
case-insensitive matching and a 100 ms timeout. Its evaluator targets patterns
at the full title, parsed edition, or parsed release group, filters conditions
for Sonarr/Radarr applicability, applies negation, and combines conditions by
type and required status. Merely matching every pattern against the raw title
would not measure CF agreement.

The pinned conditions exercise release group (1,054), release title (402),
source (268), resolution (158), indexer flag (7), language (4), release type
(4), and quality modifier (2). A comparison needs those attribute mappings,
Arr-specific condition filtering, and explicit handling of externally supplied
indexer flags. It must count unsupported conditions and timeouts rather than
silently treating them as conformance. The Go route is a bounded .NET-compatible
engine such as regexp2 under D1; compile success and semantic parity must be
measured separately. No claim about private-use legal permission is made here.

D8 requires comparable candidates; EVL-016 specifically requires Dictionarry
suite agreement. D20 and EVL-010 make Arr parser tests authoritative when CF
expectations contradict attribute detection. A future disagreement needs the
specified upstream reference and reviewed expected failure; none was invented
or filed here. Filling an empty suite with Bonnyread-authored cases would add
regression coverage, not establish Dictionarry-reference parity. Closing this
portion of OPN-019 needs an explicitly selected, attributable, nonempty
reference suite and a complete evaluator, followed by like-for-like measured
results. Selecting a newer source revision is a separate evidence change.

## Reproduce

The following commands work in fish or a POSIX shell. Use fresh temporary
checkout paths. They fetch public source only; the SQLite run uses no network
or application endpoints. Keep checkouts and any future extracted fixtures
outside the tracked workspace.

```sh
git clone --quiet --filter=blob:none --no-checkout https://github.com/Dictionarry-Hub/database.git /tmp/bonnyread-dictionarry-audit-db
git -C /tmp/bonnyread-dictionarry-audit-db rev-parse 6266304
git -C /tmp/bonnyread-dictionarry-audit-db checkout --quiet --detach 6266304cb5fef3303710026c812dce80c9380ac2
git clone --quiet --filter=blob:none --no-checkout https://github.com/Dictionarry-Hub/schema.git /tmp/bonnyread-dictionarry-audit-schema
git -C /tmp/bonnyread-dictionarry-audit-schema checkout --quiet --detach e1c2bd73d7003f254ad135eeefbbed7b47f095b1
git -C /tmp/bonnyread-dictionarry-audit-db ls-tree -r HEAD
rg -n -i 'license|licence|copyright|spdx|permission|terms' /tmp/bonnyread-dictionarry-audit-db
```

The final search prints upstream content locally; do not paste its fixture or
expression lines into tracked reports. To reproduce counts without printing
content:

```sh
python3 -c '
import pathlib, sqlite3
c = sqlite3.connect(":memory:")
c.execute("PRAGMA foreign_keys=ON")
for repo in ["schema", "db"]:
    directory = pathlib.Path("/tmp/bonnyread-dictionarry-audit-" + repo + "/ops")
    files = sorted(directory.glob("*.sql"), key=lambda p: int(p.name.split(".")[0]))
    print(repo, "operations", len(files))
    for path in files:
        c.executescript(path.read_text())
for table in ["regular_expressions", "custom_formats", "custom_format_conditions", "custom_format_tests"]:
    print(table, c.execute("SELECT COUNT(*) FROM " + table).fetchone()[0])
print("distinct_patterns", c.execute("SELECT COUNT(DISTINCT pattern) FROM regular_expressions").fetchone()[0])
print("tested_formats", c.execute("SELECT COUNT(DISTINCT custom_format_name) FROM custom_format_tests").fetchone()[0])
print("condition_types", c.execute("SELECT type, COUNT(*) FROM custom_format_conditions GROUP BY type").fetchall())
print("foreign_key_check", c.execute("PRAGMA foreign_key_check").fetchall())
'
```

For separate license evidence, clone the Profilarr and trash-pcd URLs from the
table into temporary paths and detach at the full pins shown; run
`git ls-tree -r HEAD` and `git show HEAD:LICENSE`. Exact audited object IDs are
recorded in the accompanying JSON. These are reproducibility steps, not an
instruction to redistribute content.
