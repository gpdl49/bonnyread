# TV root startup

The catalog row `tv-library` separates first setup from a registered root.

| State | Startup with `BONNYREAD_TV_LIBRARY_DIR` set |
| --- | --- |
| No row; path absent, invalid, overlapping or already marked | Fails. Nothing is registered. |
| Row exists; configured path, media kind or read-only flag differs | Fails. This is a configuration error. |
| Row exists; path matches; root absent or denied, marker missing or foreign | Starts. `tv_root` reports the fault and logs each change of reason. |

**Path match.** The stored canonical path matches as text, ignoring trailing
slashes. Any other spelling must resolve to it at that moment. A dangling
symlink is refused, because it proves nothing. To keep the tolerance, configure
the canonical path. If the stored path itself becomes a symlink, the app starts
and the root stays unavailable, because `OpenLibrary` rejects it.

**Markers.** Startup never creates or changes a marker once the row exists, so an
empty mount point is not adopted as the library.

**Migration lock.** On PostgreSQL, setup runs under the migration lock. For a
registered TV root it now reads only the catalog row there. A different spelling
is resolved after the lock is released, and `tv_root` inspects the root after
start. First setup still uses the TV directory under the lock, because
registration and the marker must succeed together. Movie and adoption roots are
still inspected under it.

**Import guards.** Grab, monitoring, import planning and the import worker each
call `inspectRoot`, and placement verifies the marker again before it writes. An
unavailable root snoozes an import for up to a day, then blocks it. An operator
can retry it after the repair. Repair needs no restart.

**Movies.** Movie imports do not read the TV root. If the TV directory exists but
is denied, movie adoption scans still fail closed with `verify excluded roots`,
because the scan cannot rule out an alias.

**Readiness.** `/readyz` keeps its meaning (DEP-012, PLT-095). The fault appears
only in domain health.

**Health coverage.** `tv_root` runs as a River job, like the other checks. With
several PostgreSQL nodes, only the node that claims a run is checked and
reported, so DEP-070's every-node rule is not met. The job uses the default
queue, which has one worker: a mount that hangs, rather than fails, can hold up
movie search, submit and observe jobs. Imports run in the separate `io` queue. The existing `roots` check has the same limit.
