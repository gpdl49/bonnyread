# First-live qualification

The milestone is being kept local. The Centerpoint draft is inactive. It
passed Kustomize and Helm rendering plus strict schema validation for 27
resources. No live credentials, mounts, routes, pods, remounts, or Flux
rollback were exercised for Bonnyread. The draft still needs a dedicated
test export, encrypted secrets, image pull access, private routing and
deployment verification before activation.

| Boundary | Evidence |
| --- | --- |
| API generator and proxy | oapi-codegen v2.9.0 strict handlers with runtime v1.10.0 and OpenAPI 3.1 passed request validation, TypeScript generation, direct replay, and TLS HTTP/2 replay through Envoy 1.39.6 from the pinned kgateway v2.5.2 image. The Envoy config was local. The controller-generated Centerpoint path remains unqualified. [API spike](https://github.com/gpdl49/bonnyread/commit/6724d4d6013cd4d01c589b90fd3a76fd2fce9d43) |
| Movie parser | The measured spike selected the D8 Arr cascade fallback on regexp2 v1.11.5. The first slice implements the bounded movie title, year and quality checks needed by the original fixture profile. Full corpus parity and the wider attribute agreement work remain open under OPN-019. [Parser spike](https://github.com/gpdl49/bonnyread/commit/6a32ced8c9692aca1b05806374615b05a3ecbfaa) |
| Same-transaction delivery | River v0.51.2 and its SQLite driver share the concrete database transaction with ent v0.14.6 on modernc SQLite v1.64.0. Local tests cover rollback, scoped attempts, retained state across reopen, and catalog migration gating. Bonnyread applies Atlas versioned migrations and River migrations before opening HTTP or starting a worker. The exclusive writer lock and single River slot exclude overlapping local finalizers. [Transaction spike](https://github.com/gpdl49/bonnyread/commit/e503229dbf46ae270864484922b6e86973f0aa28) |
| Native movie workflow | The qualification harness passed on a worker against the published NZBFast v1.11.0 Linux binary. It used authentication, the synthetic Newznab releases and NNTP article, and dropped the accepted add response before killing Bonnyread. River recovered on attempt 2. Bonnyread associated the exact ID after reopening SQLite, imported one byte-identical file and replayed the original grab reply. The downloader retained the history after a graceful restart. Reindex registered the existing fixture and left the sidecar and media intact. [Pinned NZBFast release](https://github.com/nzbfast/nzbfast/releases/tag/v1.11.0) |
| Acknowledgement vanishes | On v1.11.0, inducing real `EFBIG` errors in the queue append and rewrite let NZBFast acknowledge and publish a held duplicate ID that vanished from queue and history across two hard restarts. A separate distinct NZB recovered from a torn write. The application tests preserve the existing association or unresolved state without a second add. |
| Import safety | Native testing confirmed that a failed move and unsupported archive sidecar can report `Completed`. Application tests exercise these fields, incomplete history, locks and retry markers, root containment, and journal replay. Password-required archive and split-move cases use synthetic history fixtures. |
| Filesystem and database | Local tests reopen the database, reject concurrent writer opens, recover an interrupted stage, avoid overwriting conflicting files, and verify backup/restore. The supported placement copies the file to a stage on the library filesystem, syncs it, and publishes via a local hardlink with no replacement. The file-backed tests do not qualify a remote filesystem or Kubernetes volume remount. |
| Browser and CI | The static browser bundle built with Vite 8 and Node 24. Chromium passed the browser flow against a synthetic API at the root and a nested mount. Go tests independently checked the compiled mount paths. The initial contract PR passed the Go and OpenAPI jobs. The follow-up app and image workflows are local changes. |

## Reproduction

Run `./scripts/check`, `./scripts/check-api`, `npm --prefix web run check` and
`npm --prefix web run build` after installing the locked dependencies. Build
the `webui` tag to embed the static bundle. [README](../../README.md)

Run the native qualification harness with the checksum-verified upstream
release and both Go binaries. For a forced process exit after filesystem
publication but before the database result, run
`BONNYREAD_TEST_PROCESS_REPLAY=1 go test -run TestHardRestartAfterImportPublication ./internal/app`.
That test uses River's regular rescue timing. It checks the existing library
inode and the recovered file record. [Native harness](../../scripts/qualify-nzbfast.py) · [Import restart test](../../internal/app/import_restart_test.go)
