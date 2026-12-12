import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const vite = fileURLToPath(new URL('../node_modules/vite/bin/vite.js', import.meta.url));
const build = spawnSync(process.execPath, [vite, 'build'], {
  env: { ...process.env, BONNYREAD_WEB_BUILD_BASE: '/__BONNYREAD_BASE_PATH__' },
  stdio: 'inherit'
});

if (build.error) throw build.error;
process.exitCode = build.status ?? 1;
