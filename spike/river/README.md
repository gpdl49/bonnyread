# River and ent on SQLite

This standalone Linux/macOS spike shares one `database/sql` writer pool and one
file between modernc SQLite, generated ent clients, and River. The pinned modules
are in [go.mod](go.mod).

| Component | Pin |
| --- | --- |
| Go | 1.26.11 |
| modernc.org/sqlite | v1.64.0 |
| River and its SQLite driver | v0.51.2 |
| ent | v0.14.6 |
| Atlas, selected by ent | v0.36.2-0.20250730182955-2c6300d0a3e1 |

```sh
cd spike/river
CGO_ENABLED=0 go build ./...
CGO_ENABLED=0 go test -v ./...
CGO_ENABLED=0 go test -count=10 .
```

## Transaction boundary

- The writer pool is capped at one connection and uses WAL, foreign keys,
  `synchronous=NORMAL`, a five-second busy timeout, and modernc's
  `_txlock=immediate`. A data-directory `flock` is held from before SQLite
  opens through pool close. All participating writer processes must take it.
- `db.BeginTx` owns the transaction. The generated ent client gets a
  `entsql.NewDriver(dialect.SQLite, entsql.Conn{ExecQuerier: tx})`. Its
  internal graph transactions join the outer transaction with `dialect.NopTx`.
  The callback returns its error to the outer transaction owner, which alone
  commits or rolls back the concrete `*sql.Tx`.
- Enqueue updates the item, inserts an application event, and passes that same
  `*sql.Tx` to `Client.InsertTx`. Completion runs in the River worker context
  and calls `river.JobCompleteTx[*riversqlite.Driver]` with the same
  transaction as the item update and application event insert.
- The completion path reads the current job inside the immediate transaction.
  It checks ID, running state, attempt, attempt timestamp, and claimant history
  before making app writes. SQLite reserves the writer slot before the check,
  so another transaction cannot reclaim the job between the check and commit.
  River's automatic post-`Work` finalizer remains separate. At this pin its
  SQLite update is guarded by job ID and running state, which leaves a gap if
  overlapping attempts can reach that finalizer. The tests exercise the
  application's fenced completion path and a live worker's successful path.
  [Pinned River update SQL](https://github.com/riverqueue/river/blob/v0.51.2/riverdriver/riversqlite/internal/dbsqlc/river_job.sql).

## Migration ownership

Under the same writer lock, `ent.Client.Schema.Create` uses ent's Atlas-backed
schema reconciliation for the two application tables. The spike uses that
state-based entry point for its fixture schema. `rivermigrate.Migrate(DirectionUp)`
applies River's embedded SQLite migrations and records them in River's own
ledger. The migration test checks the table boundary, the full River migration
line, and repeat startup with existing data.

The focused tests also check rollback after all three writes at each transaction
boundary, visibility through an independent read-only pool, a clean close and
reopen followed by real River worker execution, stale claim rejection, and
second-writer exclusion at both the process and SQLite transaction levels.
