# Naming schemes increment: storage, selection, preview and rename plans

> Dated contract; [the import specification](../spec/06-import.md) (IMP-059–068) is current. Since then, applying a rename plan and TV schemes have shipped, and the stand-in `naming_assignments` table was dropped. `GET`/`PUT /api/v1/naming/assignment` remains.

Status: **accepted** (2026-12-14): stand-in assignment table, read-only rename plan first, and the `internal/domain/naming/SPEC.md` grammar and validation text adopted into IMP-060 and IMP-065. The migration and OpenAPI operations below are in the contract PR. Root-owned contract draft for the next movie
increment. It follows #3 (pure renderer), #5 (built-in scheme on import) and #8
(D23, IMP-067 built-in scheme text). Requirements: IMP-059–068
(`spec/06-import.md`), DOM-043/044/046/098 (`spec/02-domain-model.md`), and
`internal/domain/naming/SPEC.md` "What integration still has to supply".

## Starting point

- Imports render with `naming.RenderBuiltInMovie`, the DOM-044 last fallback.
  The destination is journaled on the Download row and reused on retry.
- The catalog has no `RootFolder`, `SlotDefinition` or `TitleSlot` entities yet.
  First-live has one configured library root and one movie slot. Adopted
  movies (`Movie.slot_path` set) are read-only.
- The settings preview already reads Radarr `/api/v3/config/naming` and marks
  `naming.movieFile`, `naming.movieFolder`, `naming.renameMovies`,
  `naming.replaceIllegalCharacters` and the colon format as mapped or manual.

## Scope of this increment

_2026-12-29._ D41 adds a P1 automatic rename trigger when metadata changes the rendered name. It queues the affected title, skips library files that are seeding and refreshes the media server. This is decided, not built yet.

1. Persist user naming schemes for the movie kind.
2. Select a scheme for the library root, resolving DOM-044 with the levels
   that exist today.
3. Validate and preview templates without saving.
4. Create a scheme from a Radarr settings preview, with provenance.
5. Compute a **read-only** rename plan (IMP-068) for imported library files.

Out of scope: applying renames (needs the IMP-044 `ImportOp` journal, which is
the next increment), other kinds, `{Slot Name}` (OPN-124), and profile-database
preset import (D9).

## Persistence (additive Atlas migration)

```
naming_scheme {
  id            text pk            -- "ns_" + random
  kind          text  enum(movie)  -- DOM-002 string enum
  name          text  1..64, unique(kind, name)
  templates     json  {container_folder: string, file: string}
  options       json  {rename: bool, colon_mode, colon_custom?, illegal_mode}
  source_preset json? {source: "radarr_settings_preview", originHost,
                       appVersion, capturedAt}   -- provenance only, no secrets
  version       int   >= 1, optimistic concurrency
  created_at, updated_at
}

naming_assignment {
  id         integer pk
  scope      text enum(root_folder)   -- later: slot_definition, title_slot
  scope_ref  text                      -- "library" for the configured root
  scheme_id  text -> naming_scheme.id  -- checked by the app (no FK, like the other tables)
  updated_at
  unique(scope, scope_ref), index(scheme_id)
}

extra_file += language text default '', forced bool default false,
              hearing_impaired bool default false   -- subtitle tags from #13
```

- The built-in scheme is code, not a row. The API exposes it as
  `builtin:movie`, read-only. No assignment means the built-in applies.
- `naming_assignment` stands in for `RootFolder.default_naming_scheme` until
  DOM-098 RootFolders exist. When they land, an expand/contract migration
  copies each assignment into the FK column and drops the table (RDM-001).
  _Update 2026-12-16:_ RootFolders landed in #26–#31 and
  `naming_assignments` was dropped directly before the first release
  (`decisions.md` D25).
- Writes validate with `naming.Validate` and `naming.ValidateOptions` in the
  same transaction and reject any error-level issue. Container templates
  reject file-scoped tokens (IMP-065).
- Deleting an assigned scheme returns 409. The catalog uses no foreign keys,
  so the reference is checked in the write transaction.

## Resolution and import

- `ResolveMovieScheme(ctx, tx)` returns the assigned scheme, else the built-in
  (DOM-044 with only the root level present). It is a pure function over rows
  read in the planning transaction.
- `planImport` renders with the resolved scheme. The journaled destination
  rule is unchanged: a scheme change affects only downloads not yet planned.
- `rename: false` keeps the original release file name under the rendered
  folder, as Radarr does. The extension rules from #5 still apply.
- Placement keeps #5's containment, case and Unicode collision checks and
  no-overwrite publication.

## API (`/api/v1`, cookie auth with the existing origin checks)

Permissions follow `10-identity-and-access.md`: `media_management:read`,
`:create`, `:update` and `:delete`. First-live has only the Owner.

| Operation | Purpose |
|---|---|
| `GET /naming/schemes` | List built-in and stored schemes |
| `POST /naming/schemes` | Create; 422 with validation issues |
| `GET /naming/schemes/{id}` | Read, with `ETag: "<version>"` |
| `PUT /naming/schemes/{id}` | Replace; requires `If-Match`, 412 on mismatch; built-in is 405 |
| `DELETE /naming/schemes/{id}` | 204, 409 if assigned |
| `POST /naming/preview` | Render templates and options against sample movies and up to 20 catalog movies; returns paths, warnings and validation issues; never persists |
| `GET /naming/assignment` / `PUT /naming/assignment` | Read or set the library root's scheme (`null` resets to built-in) |
| `POST /naming/schemes/from-settings-preview` | Create a scheme from a fresh Radarr preview read through the configured origin; maps `colonReplacementFormat` to `ColonMode`; fields that cannot map are `manual` and block creation (422) unless `acceptDefaults` is set, then they are reported as `defaulted` |
| `GET /naming/rename-plan` | IMP-068 diff for imported movie and TV files |
| `POST /naming/rename-plan/apply` | Re-plan and apply the `rename` entries (optionally limited to `mediaFileIds`) |

Rename-plan entries: `{media_file_id, movie_id, kind, root_id, series_id?,
episode_ids?, scheme_id?, current_path, proposed_path, status, reason?}` with
`status` in `unchanged | rename | blocked`, and `reason` in
`adopted_read_only | collision | empty_path | invalid_scheme | missing`.
Movie entries use the movie root's scheme; TV entries resolve their scheme
per series (TitleSlot override, then the TV root default, then built-in) and
render below the series folder. Collisions are checked per root between
proposed paths and against existing catalog and on-disk entries with the #5
case and Unicode key. Adopted files always report `blocked/adopted_read_only`
and are never moved.

Apply (IMP-068, IMP-073) re-plans under the library root lock and, per file
in one transaction, renames the media file without ever replacing an existing
path (hard link then unlink, or a checked rename), moves its extras into the
new folder with the new stem, updates `CatalogFile.path` and the extra paths,
suppresses the watcher for both paths and publishes `file.moved`. Entries that
are no longer `rename`, whose root is unavailable or read-only, or whose
destination appeared since planning are skipped with a reason, and a failure
puts back the files already moved. Apply runs synchronously in the request
rather than as a `lib:title` job (IMP-093). Rename plans triggered by metadata
changes (IMP-068's second sentence) are not built yet (OPN-213).

Events: `naming` topic, `scheme.created|updated|deleted` and
`assignment.updated`, published through the existing outbox in the write
transaction. Payloads carry ids and versions only.

## Tests and acceptance

- Migration: applies on an empty and a populated first-live database; the
  pre-migration backup (DEP-093) and staged restore (#7) still pass; River
  conformance (#9) unchanged.
- Validation and round trip of each published Radarr preset already in
  `internal/domain/naming/testdata`; Radarr preview mapping for every
  `colonReplacementFormat` value in the pinned fixtures.
- Import uses the assigned scheme; the journaled destination survives a
  scheme change between plan and commit and a hard restart.
- Rename plan: unchanged, rename, collision (case and Unicode), empty path and
  adopted cases; stable output order; no filesystem writes (checked by a
  read-only fixture root).
- Concurrency: `If-Match` mismatch, delete while assigned.
- Browser: create, preview, assign and view a rename plan in the UI, with axe
  checks, in the e2e suite from #11.

## Work packages after approval

1. **Root:** migration, ent schema, OpenAPI operations and generated code,
   event names. Lands first.
2. **Backend (Codex):** store layer, resolution, handlers, preview,
   from-settings-preview mapping, rename plan, import wiring, Go tests.
3. **UI and browser tests (Claude Code):** naming page using the generated
   client, rename-plan view, e2e and axe coverage.

## Decisions (settled 2026-12-14)

1. Use the `naming_assignment` stand-in now, or build a minimal DOM-098
   `RootFolder` first and hang `default_naming_scheme` on it. Recommendation:
   the stand-in, because RootFolder brings markers, health checks and
   multi-root behaviour that are a separate increment.
2. Ship the read-only rename plan now and apply renames with the `ImportOp`
   journal next. Recommendation: yes, because rename apply is the first
   filesystem mutation outside import and needs IMP-044's journal.
3. Spec text proposed in `internal/domain/naming/SPEC.md` (IMP-060 wrapper production
   and brace affixes; template validation rules) is adopted with this
   increment's contract PR.
