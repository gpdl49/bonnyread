# OPN-058 spike: go-git push from a depth-1 clone

Tests whether go-git can publish a PCD commit whose parent is a shallow commit
(`07-profiles.md` PRF-064, `14-roadmap.md` RDM-017, `15-open-items.md`
OPN-058). This is spike code only and the main module does not import it.

## Setup

- Each test makes its own disposable bare repository under `t.TempDir()` and
  seeds it with synthetic data: `pcd.json`, six `ops/N.seed.sql` commits on
  `main`, an annotated tag on an old commit and a `next` side branch. A depth-1
  clone of `main` therefore sees refs in the advertisement whose objects it does
  not have.
- The remote is served over **HTTPS** by the real `git http-backend` (CGI) on
  an `httptest` TLS server. go-git gets the server's CA through `CABundle`.
  Fetching is anonymous. Pushing needs basic auth
  `x-access-token:<synthetic token>`, as in PRF-007.
- The remote is strict: `receive.fsckObjects`, `receive.denyNonFastForwards`
  and `receive.denyDeletes` are all on. After each push the test runs
  `git fsck --full --strict` on it and checks that every seeded commit, the tag
  and the side branch are still there.
- The publisher side uses only go-git. The test uses the git CLI only to build
  and inspect the disposable remotes, never to publish.
- The test server can inject faults: it can drop the success response after
  receive-pack has run, fail a push without writing, or fail ls-remote and
  fetch.
- No test pushes to a network remote.

## Run

```sh
cd spike/pcdpush
go test -count=1 -v ./...    # about 5 s; needs git with git-http-backend
```

## Versions

| Component | Version |
| --- | --- |
| go-git | v5.19.5 (`go.mod`) |
| Go | go1.27.1 linux/arm64 |
| git, remote side only | 2.53.0 |

## Results (2026-12-25)

All 22 tests pass. They also passed with `-count=3`.

| Test | What it checks | Result |
| --- | --- | --- |
| `TestShallowCloneIsDepthOne` | The clone has one commit, the tip is in `.git/shallow` and its parent is absent | yes |
| `TestPushFromShallowClone` | A commit on top of the shallow tip pushes. Its remote parent is the old tip, the remote has 7 commits and strict fsck is clean | **pushes** |
| `TestConsecutivePushesFromShallowClone` | Two publishes in a row from one clone | pushes |
| `TestPushTwoLocalCommitsAtOnce` | One pack holding two commits above the shallow boundary | pushes |
| `TestPushOnShallowMergeTip` | The shallow tip is a merge commit with two missing parents | pushes |
| `TestAnonymousPushNeedsAuth` | A push without a token | `transport.ErrAuthenticationRequired`; remote unchanged |
| `TestNonFastForwardRejected` | A stale shallow clone pushes after another publisher | refused before any pack is sent, but with **`plumbing.ErrObjectNotFound`**; remote unchanged; classified stale |
| `TestNonFastForwardFromFullClone` | The same push from a full clone, for contrast | plain-text error `non-fast-forward update: refs/heads/main`, which matches no exported sentinel |
| `TestStaleAfterPreCheck` | The remote moves between an ls-remote pre-check and the push | refused; classified stale |
| `TestForcedStalePushRefusedByRemote` | A forced stale push against a `denyNonFastForwards` remote | the remote rejects it (`non-fast-forward`); history kept |
| `TestRetryAfterNonFastForwardInPlace` | PRF-060 restart: fetch at depth 1 into the existing clone, hard-reset to the new tip, recommit, push | pushes; the parent is the other publisher's commit |
| `TestRetryAfterNonFastForwardFreshClone` | PRF-060 restart from a new depth-1 clone | pushes |
| `TestLostSuccessResponseReconciled` | receive-pack runs but the client gets a 502 | push errors; remote tip == attempted; **reconciled** (no replay) |
| `TestLostSuccessThenBuriedReconciled` | As above, then another publisher builds on the landed commit | the walk finds attempted; reconciled, not stale |
| `TestTipLookupFailureUnknown` | Lost response and ls-remote fails | **unknown**; the write had in fact landed, so a replay would duplicate it |
| `TestAmbiguousFailureAtBaseUnknown` | The server returns 500 without writing; tip still at base | unknown: the error is not a definite pre-write refusal |
| `TestAuthRefusalFailed` | Anonymous push; tip at base | failed (definite, nothing written) |
| `TestDivergenceBeyondWalkDepth` | Remote is 3 commits ahead and lacks attempted | walk depth 2: unknown; depth 32: stale |
| `TestDisconnectedRootUnknown` | Remote main rewritten to an unrelated parentless root | unknown (the walk never reaches base) |
| `TestMixedAncestry` | Tip merges a based line with an unrelated root | attempted absent: unknown; attempted present (lost response): reconciled |
| `TestFetchErrorAfterListUnknown` | ls-remote succeeds and shows divergence, then the walk's fetch fails | unknown |
| `TestDeepenFallback` | The OPN-058 fallback: fetch at depth 3 into the clone, then push | works (3 local commits); pushes |

## Findings

1. **go-git v5.19.5 can push from a depth-1 clone.** It builds the pack against
   the advertised remote tip, which is the shallow commit, so it never needs
   the missing parents. A strict receiving git accepts the pack and its history
   stays intact. The deepen-on-publish fallback is not needed, though it also
   works.
2. **The push error says nothing reliable about the outcome.** Without force,
   go-git checks fast-forward on the client by walking from the new commit to
   find the remote's old tip. In a shallow clone that walk crosses the shallow
   boundary and returns `plumbing.ErrObjectNotFound` (`remote.go`
   `isFastForward`, called with `earliestShallow == nil`). The push fails
   safely, since nothing is sent, but the error cannot be told apart from real
   corruption. Even from a full clone, the non-fast-forward error is an
   unexported `fmt.Errorf` string. In the other direction, a push whose success
   response is lost (`TestLostSuccessResponseReconciled`) returns an error
   although the ref moved.

   **The publisher therefore classifies every failed push by remote state
   before acting**, never by error type. `classifyPush` in `harness_test.go`
   is the reference version. It takes the draft's base commit and the
   attempted commit:

   | Remote state after a push error | Outcome | Publisher action |
   | --- | --- | --- |
   | ls-remote fails | unknown | surface it; no replay |
   | tip == attempted | reconciled | treat as published (lost success response) |
   | tip == base, auth refusal | failed | surface it (token request, PRF-007) |
   | tip == base, any other error | unknown | surface it; no replay (the write may still land) |
   | tip elsewhere, walk from tip finds attempted | reconciled | treat as published |
   | tip elsewhere, every path from tip reaches base without attempted | stale | PRF-060 restart from fetch, once |
   | tip elsewhere, a path truncated by depth or ending at a root other than base (rewritten or unrelated history), or fetch fails | unknown | surface it; no replay |

   Reconciliation (tip == attempted, or attempted reachable) is always checked
   before divergence is concluded. Only a proven stale outcome triggers
   PRF-060's restart. Unknown is never replayed blindly, because a landed
   write replayed would publish the same ops twice. To prove staleness, the
   walk fetches the remote tip at depth 32 and does not cross base, since
   attempted is a child of base. An ls-remote pre-check can avoid building a
   doomed commit, but it cannot close the race (`TestStaleAfterPreCheck`).

   3. **A restart can fetch in place or re-clone.** Fetches into an existing
   shallow clone, including classification's depth-32 fetch, leave entries in
   `.git/shallow` whose parents have since arrived, because go-git does not
   prune them. Pushes still work. Re-cloning at depth 1 avoids accumulating state and is the simpler
   restart.
4. **The remote's own guard protects history.** A forced push is refused by a
   remote that denies non-fast-forwards. bonnyread never forces (PRF-062), so
   this guard is defence in depth, not the main protection.

## Limits

- The only server is `git http-backend` (git 2.53). Hosted forges (GitHub,
  GitLab, Gitea) run their own receive paths. The client-side behaviour
  measured here does not depend on the server, but nothing was pushed to a real
  forge.
- Only HTTPS smart transport (protocol v0/v1, which is what go-git v5 speaks)
  was tested. go-git's `file://` transport runs an external `git-receive-pack`
  binary, so it was not used and is out of scope under PRF-007.
- go-git v6 (beta) was not tested. Re-run this spike when bumping go-git:
  `TestNonFastForwardRejected` fails if the stale-push error changes.
- Lost responses were simulated by a proxy that discards the backend's
  answer. Real timeouts, where the server may write after the client has
  given up, are why the at-base case is unknown; that timing was not measured.
- The true race between the server-side ref update and a concurrent push was
  not exercised. git's receive-pack checks the old value per command, and the
  test relies on that guarantee rather than measuring it.
