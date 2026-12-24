import { once } from 'node:events';
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { createConnection, createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createInterface } from 'node:readline';
import { expect, test } from '@playwright/test';
import { binaries, Stack } from './stack';

test('stack uses the fixture’s bound HTTP and NNTP listeners', async () => {
  const stack = await Stack.create();
  try {
    const { http, nntp } = JSON.parse(await readFile(join(stack.dirs.root, 'fixture-listeners.json'), 'utf8'));
    expect(http).toMatch(/^127\.0\.0\.1:[1-9]\d*$/);
    expect(nntp).toMatch(/^127\.0\.0\.1:[1-9]\d*$/);
    expect(nntp).not.toBe(http);

    const origin = `http://${http}`;
    const response = await fetch(`${origin}/api?t=movie&q=Lantern+Harbor&apikey=${stack.secrets.indexer}`);
    expect(response.status).toBe(200);
    expect((await response.text()).includes(`${origin}/get/`)).toBe(true);

    const socket = createConnection({ host: '127.0.0.1', port: Number(nntp.split(':')[1]) });
    const lines = createInterface({ input: socket });
    try {
      const [greeting] = await once(lines, 'line', { signal: AbortSignal.timeout(5_000) });
      expect(greeting).toBe('201 Bonnyread fixture ready');
    } finally {
      lines.close();
      socket.destroy();
    }
  } finally {
    await stack.dispose();
  }
});

test('stack reports a fixture bind failure without exposing startup output', async () => {
  const { fixture } = binaries();
  const root = await mkdtemp(join(tmpdir(), 'bonnyread-fixture-bind-'));
  const occupied = createServer();
  try {
    occupied.listen(0, '127.0.0.1');
    await once(occupied, 'listening');
    const address = occupied.address();
    if (!address || typeof address === 'string') throw new Error('expected a TCP port');
    const wrapper = join(root, 'fixture-with-occupied-port');
    await writeFile(wrapper, `#!${process.execPath}
const { spawnSync } = require('node:child_process');
const args = process.argv.slice(2);
args[args.indexOf('-nntp') + 1] = '127.0.0.1:${address.port}';
console.error('synthetic startup secret', process.env.BONNYREAD_FIXTURE_NNTP_PASSWORD);
const result = spawnSync(${JSON.stringify(fixture)}, args, { stdio: 'inherit' });
process.exit(result.status ?? 125);
`, { mode: 0o700 });

    process.env.BONNYREAD_E2E_FIXTURE = wrapper;
    await expect(Stack.create().then((stack) => stack.dispose())).rejects.toThrow(
      /^fixture providers: exited with code 1; NNTP listener address already in use$/
    );
  } finally {
    process.env.BONNYREAD_E2E_FIXTURE = fixture;
    occupied.close();
    await rm(root, { recursive: true, force: true });
  }
});
