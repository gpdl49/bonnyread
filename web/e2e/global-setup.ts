import { spawnSync } from 'node:child_process';
import { mkdtempSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { repo } from './support/stack';

function run(command: string, args: string[], cwd: string) {
  const result = spawnSync(command, args, { cwd, stdio: 'inherit' });
  if (result.error) throw result.error;
  if (result.status !== 0) throw new Error(`${command} ${args.join(' ')} exited with ${result.status}`);
}

/**
 * Builds the SPA and the real Go binaries once per run. Set
 * BONNYREAD_E2E_BONNYREAD, BONNYREAD_E2E_BONNYREAD_STAGED and
 * BONNYREAD_E2E_FIXTURE to reuse prebuilt binaries (both bonnyread binaries
 * must embed the current web build). The staged binary is the same command
 * built with -tags stagedrequests, which adds the draft request routes.
 */
export default function globalSetup() {
  const env = process.env;
  if (env.BONNYREAD_E2E_BONNYREAD && env.BONNYREAD_E2E_BONNYREAD_STAGED && env.BONNYREAD_E2E_FIXTURE) return;
  const out = mkdtempSync(join(tmpdir(), 'bonnyread-e2e-bin-'));
  run('npm', ['run', 'build'], join(repo, 'web'));
  run('go', ['build', '-tags', 'webui', '-o', join(out, 'bonnyread'), './cmd/bonnyread'], repo);
  run('go', ['build', '-tags', 'webui,stagedrequests', '-o', join(out, 'bonnyread-staged'), './cmd/bonnyread'], repo);
  run('go', ['build', '-o', join(out, 'bonnyread-fixture'), './cmd/fixture'], repo);
  process.env.BONNYREAD_E2E_BONNYREAD = join(out, 'bonnyread');
  process.env.BONNYREAD_E2E_BONNYREAD_STAGED = join(out, 'bonnyread-staged');
  process.env.BONNYREAD_E2E_FIXTURE = join(out, 'bonnyread-fixture');
}
