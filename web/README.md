# Bonnyread browser app

Use Node 24 LTS. Run these commands from `web/`.

```sh
npm ci
npm run check
npm run build
```

The generated types come from the first-live contract snapshot in `../api/openapi/first-live.yaml`.
Update the snapshot and run `npm run generate` when that contract changes. The check rejects
generated types that are out of sync.

## Go embedding

Embed `build/`. Before serving `build/index.html`, replace every occurrence of the literal
`/__BONNYREAD_BASE_PATH__` in that HTML with the normalized mount path, for example
`/bonnyread`. Use the empty string for a root mount. Validate the configured prefix as a
same-origin URL path safe for literal insertion into both HTML attributes and JavaScript
strings. Use a leading slash for non-root prefixes and omit their trailing slash. Redirect
the bare prefix to the mounted root with a trailing slash. Serve `build/_app/` under the
same prefix and retain the inline SvelteKit bootstrap in the shell.

Mount `/api/v1/` under that prefix as well. SvelteKit reads its runtime base from the shell.
Both the API client and EventSource use it with same-origin cookies. Serve the shell and
assets without rewriting the hashed bundles. `npm run dev` runs at the root and expects
the API on that origin.

## Browser end-to-end tests

`npm run test:e2e` (or `../scripts/check-web-e2e` from the repository root) runs the
Playwright suite in `e2e/` against the real Go binary and synthetic providers. See the
repository README's "Browser tests" section.

## Browser smoke

After building, run `npx playwright-core install chromium` once on a host with Chromium's
system libraries and then run `npm run smoke`. Set `CHROMIUM_EXECUTABLE` to use an installed
Chromium binary. The smoke serves the built SPA and a synthetic API over loopback at both
root and a nested prefix.

The activity feed shows import phase and reason codes from the API. The deployment
contract exposes job lookup by ID, so the Jobs panel tracks grab and reindex responses,
and accepts an ID for other jobs. The recent search and tracked jobs are retained in the
current browser tab.
