// Assembles desktop/app/dist: the bundled SvelteKit build at the root and the
// first-run screens under desktop/. Build the web UI first with
// `npm --prefix web ci && npm --prefix web exec vite build` and an empty
// BONNYREAD_WEB_BUILD_BASE (see desktop/app/README.md).
import { cpSync, existsSync, mkdirSync, rmSync, writeFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const app = fileURLToPath(new URL('..', import.meta.url));
const web = fileURLToPath(new URL('../../../web/build', import.meta.url));
const dist = `${app}dist`;

rmSync(dist, { recursive: true, force: true });
mkdirSync(dist, { recursive: true });
if (existsSync(`${web}/index.html`)) {
  cpSync(web, dist, { recursive: true });
} else if (process.argv.includes('--allow-missing-web')) {
  writeFileSync(`${dist}/index.html`, '<!doctype html><title>Bonnyread</title><p>The web UI was not built into this app.</p>\n');
} else {
  console.error(`missing ${web}/index.html: build the web UI first, or pass --allow-missing-web`);
  process.exit(1);
}
cpSync(`${app}ui`, `${dist}/desktop`, { recursive: true });
console.log(`assembled ${dist}`);
