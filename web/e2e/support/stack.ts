import { spawn, type ChildProcess } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { closeSync, openSync } from 'node:fs';
import { cp, mkdir, mkdtemp, readFile, realpath, rm, writeFile } from 'node:fs/promises';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { FakeArr } from './fake-arr';
import { category, FakeNZBFast, tvCategory } from './fake-nzbfast';
import { FakeTMDb } from './fake-tmdb';
import { FakeTVDB } from './fake-tvdb';

export const repo = fileURLToPath(new URL('../../../', import.meta.url));
export const fixtureMedia = join(repo, 'internal/platform/fixture/lantern-harbor.mp4');
const adoptionFixture = join(repo, 'testdata/library-adoption/Lantern Harbor (2024)');
const previewFixtures = join(repo, 'testdata/settings-preview');

/** Credential-like values in radarr-hostile.json that must never reach the browser. */
export const hostileRadarrSecrets = [
  'IDXSECRET-91b2c3d4', 'TORSECRET-55aa66bb', 'TOKSECRET-12ab34cd', 'DLSECRET-0a1b2c3d',
  'DLUSER-leaky', 'DLPASS-9z8y7x6w', 'QBPASS-77665544', 'LEAK-URL-PW'
];

export function binaries() {
  const bonnyread = process.env.BONNYREAD_E2E_BONNYREAD;
  const fixture = process.env.BONNYREAD_E2E_FIXTURE;
  if (!bonnyread || !fixture) throw new Error('global setup did not provide the Go binaries');
  return { bonnyread, fixture };
}

function token(prefix: string) {
  return `${prefix}-${randomBytes(16).toString('hex')}`;
}

class PortTakenError extends Error {}

async function freePort() {
  const server = createServer();
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  const { port } = server.address() as { port: number };
  await new Promise<void>((resolve) => server.close(() => resolve()));
  return port;
}

type Launch = {
  child: ChildProcess;
  logPath: string;
  spawnError?: string;
};

function exited(child: ChildProcess) {
  return child.exitCode !== null || child.signalCode !== null;
}

function loopbackAddress(address: unknown): address is string {
  return typeof address === 'string' && /^127\.0\.0\.1:[1-9]\d{0,4}$/.test(address) &&
    Number(address.split(':')[1]) <= 65535;
}

async function waitForStartup(launch: Launch, what: string, check: (signal: AbortSignal) => Promise<true | string>) {
  const signal = AbortSignal.timeout(30_000);
  let progress = 'awaiting first startup check';
  while (!signal.aborted && !launch.spawnError && !exited(launch.child)) {
    const result = await check(signal);
    if (result === true) {
      if (!signal.aborted && !launch.spawnError && !exited(launch.child)) return;
      break;
    }
    progress = result;
    if (!launch.spawnError && !exited(launch.child) && !signal.aborted) {
      await new Promise((resolve) => setTimeout(resolve, 100));
    }
  }

  // Logs can contain URLs, credentials and paths. Classify known startup
  // failures without copying any child output into the exception.
  const { child, spawnError, logPath } = launch;
  const reason = spawnError ? `spawn failed (${spawnError})` :
    child.signalCode ? `terminated by ${child.signalCode}` :
    child.exitCode !== null ? `exited with code ${child.exitCode}` : 'timed out';
  const log = exited(child) ? await readFile(logPath, 'utf8').catch(() => '') : '';
  const bind = /listen tcp [^\n]+: bind: address already in use/.test(log);
  const listener = log.includes('bind fixture NNTP listener:') ? 'NNTP listener' :
    log.includes('bind fixture HTTP listener:') ? 'HTTP listener' : 'listener';
  if (bind) {
    const message = `${what}: ${reason}; ${listener} address already in use`;
    if (listener === 'listener') throw new PortTakenError(message);
    throw new Error(message);
  }
  throw new Error(`${what}: ${reason}; ${progress}`);
}

async function startupStatus(url: string, signal: AbortSignal) {
  const response = await fetch(url, { signal, redirect: 'manual' }).catch(() => undefined);
  // Readiness checks only use the HTTP status.
  await response?.body?.cancel().catch(() => {});
  return response?.status;
}

/**
 * One disposable Bonnyread deployment: the real Go binary with fresh state,
 * download, library and read-only adoption roots, the Go fixture providers
 * (metadata, Newznab, NNTP), a fake NZBFast, fake Radarr/Sonarr origins and
 * fake TheTVDB and TMDb origins, all on random loopback ports.
 */
export class Stack {
  readonly secrets = {
    owner: token('owner-pw'),
    indexer: token('indexer-key'),
    nntp: token('nntp-pw'),
    nzbfast: token('nzbfast-key'),
    radarr: token('radarr-key'),
    sonarr: token('sonarr-key'),
    sonarrIndexer: token('sonarr-indexer-secret')
  };
  readonly username = 'owner';
  origin = '';
  dirs!: Record<'root' | 'state' | 'downloads' | 'library' | 'tvLibrary' | 'adoption' | 'tmp', string>;
  nzbfast!: FakeNZBFast;
  radarr!: FakeArr;
  sonarr!: FakeArr;
  tvdb!: FakeTVDB;
  tmdb!: FakeTMDb;
  private app?: ChildProcess;
  private fixture?: ChildProcess;
  private env: NodeJS.ProcessEnv = {};
  private launches = 0;

  /** The SQLite state database, for tests that set policy no API exposes yet. */
  get database() {
    return join(this.dirs.state, 'bonnyread.sqlite3');
  }

  /** Every secret the browser must never see, including fixture credentials. */
  get forbidden() {
    return [...Object.values(this.secrets), ...hostileRadarrSecrets, ...(this.tvdb?.issued ?? [])];
  }

  static async create(options: { tvMonitoring?: boolean } = {}) {
    // Bonnyread takes a fixed port so restarts retain their browser origin.
    // Retry if another process claims that port before Bonnyread binds.
    for (let attempt = 1; ; attempt++) {
      const stack = new Stack();
      try {
        await stack.prepare(options);
        await stack.start();
        return stack;
      } catch (error) {
        await stack.dispose();
        if (attempt >= 3 || !(error instanceof PortTakenError)) throw error;
      }
    }
  }

  private async prepare({ tvMonitoring }: { tvMonitoring?: boolean }) {
    // Realpath so the configured download root matches NZBFast's reported out_dir.
    const root = await realpath(await mkdtemp(join(tmpdir(), 'bonnyread-e2e-')));
    this.dirs = {
      root,
      state: join(root, 'state'),
      downloads: join(root, 'downloads'),
      library: join(root, 'library'),
      tvLibrary: join(root, 'tv-library'),
      adoption: join(root, 'adoption'),
      tmp: join(root, 'tmp')
    };
    for (const dir of Object.values(this.dirs)) await mkdir(dir, { recursive: true });
    await cp(adoptionFixture, join(this.dirs.adoption, 'Lantern Harbor (2024)'), { recursive: true });
    const secretFile = async (name: string, value: string) => {
      const path = join(root, name);
      await writeFile(path, value, { mode: 0o600 });
      return path;
    };

    this.nzbfast = new FakeNZBFast(this.secrets.nzbfast, this.dirs.downloads, fixtureMedia,
      tvMonitoring ? [category, tvCategory] : [category]);
    this.radarr = new FakeArr(join(previewFixtures, 'radarr-hostile.json'), this.secrets.radarr);
    this.sonarr = new FakeArr(join(previewFixtures, 'sonarr.json'), this.secrets.sonarr, {
      REDACTED: this.secrets.sonarrIndexer
    });
    this.tvdb = new FakeTVDB();
    this.tmdb = new FakeTMDb();
    await Promise.all([
      this.nzbfast.listen(), this.radarr.listen(), this.sonarr.listen(), this.tvdb.listen(), this.tmdb.listen()
    ]);

    // Import sample detection waits for ffprobe (IMP-015, IMP-031). Like the
    // Go tests' runtimeProber, a stand-in reports a one-hour 1080p video for
    // every file, so the placeholder fixture payloads import on hosts without
    // ffmpeg.
    const bin = join(root, 'bin');
    await mkdir(bin);
    await writeFile(join(bin, 'ffprobe'), [
      '#!/bin/sh',
      'if [ "$1" = -version ]; then echo "ffprobe version e2e-stand-in"; exit 0; fi',
      `echo '{"format":{"format_name":"mov,mp4,m4a,3gp,3g2,mj2","duration":"3600.000000"},` +
        `"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1920,"height":1080}]}'`,
      ''
    ].join('\n'), { mode: 0o755 });
    const clean = { PATH: `${bin}:${process.env.PATH ?? '/usr/bin:/bin'}`, TMPDIR: this.dirs.tmp, HOME: this.dirs.tmp };
    const announcement = join(root, 'fixture-listeners.json');
    const fixture = this.launch(binaries().fixture,
      ['-http', '127.0.0.1:0', '-nntp', '127.0.0.1:0', '-announce-listeners'],
      {
        ...clean,
        BONNYREAD_FIXTURE_INDEXER_KEY: this.secrets.indexer,
        BONNYREAD_FIXTURE_NNTP_USER: 'fixture',
        BONNYREAD_FIXTURE_NNTP_PASSWORD: this.secrets.nntp
      }, 'fixture.log', announcement);
    this.fixture = fixture.child;
    let fixtureOrigin = '';
    await waitForStartup(fixture, 'fixture providers', async (signal) => {
      if (!fixtureOrigin) {
        const line = await readFile(announcement, 'utf8');
        if (!line.endsWith('\n')) return 'awaiting listener announcement';
        let listeners: { http?: unknown; nntp?: unknown } | null;
        try {
          listeners = JSON.parse(line);
        } catch {
          throw new Error('invalid fixture listener announcement');
        }
        if (!loopbackAddress(listeners?.http) || !loopbackAddress(listeners?.nntp) ||
            listeners.http === listeners.nntp) throw new Error('invalid fixture listener announcement');
        fixtureOrigin = `http://${listeners.http}`;
      }
      const status = await startupStatus(`${fixtureOrigin}/livez`, signal);
      return status === 204 || `/livez ${status ?? 'did not respond'}`;
    });

    const appPort = await freePort();
    this.origin = `http://127.0.0.1:${appPort}`;
    this.env = {
      ...clean,
      BONNYREAD_STATE_DIR: this.dirs.state,
      // The suite seeds its own profile databases (support/pcd.ts).
      BONNYREAD_PROFILE_DEFAULTS: 'false',
      BONNYREAD_DOWNLOAD_DIR: this.dirs.downloads,
      BONNYREAD_LIBRARY_DIR: this.dirs.library,
      ...(tvMonitoring ? { BONNYREAD_TV_LIBRARY_DIR: this.dirs.tvLibrary } : {}),
      BONNYREAD_ADOPTION_ROOTS: this.dirs.adoption,
      BONNYREAD_INDEXER_URL: fixtureOrigin,
      BONNYREAD_INDEXER_KEY_FILE: await secretFile('indexer-key', this.secrets.indexer),
      BONNYREAD_NZBFAST_URL: this.nzbfast.origin,
      BONNYREAD_NZBFAST_KEY_FILE: await secretFile('nzbfast-key', this.secrets.nzbfast),
      BONNYREAD_RADARR_PREVIEW_ORIGIN: this.radarr.origin,
      BONNYREAD_RADARR_PREVIEW_KEY_FILE: await secretFile('radarr-key', this.secrets.radarr),
      BONNYREAD_SONARR_PREVIEW_ORIGIN: this.sonarr.origin,
      BONNYREAD_SONARR_PREVIEW_KEY_FILE: await secretFile('sonarr-key', this.secrets.sonarr),
      // Test-only overrides for the metadata providers.
      BONNYREAD_TVDB_ORIGIN: this.tvdb.origin,
      BONNYREAD_TMDB_ORIGIN: this.tmdb.origin,
      BONNYREAD_BOOTSTRAP_OWNER_USERNAME: this.username,
      BONNYREAD_BOOTSTRAP_OWNER_PASSWORD_FILE: await secretFile('owner-password', this.secrets.owner),
      BONNYREAD_BASE_URL: this.origin,
      BONNYREAD_HTTP_ADDR: `127.0.0.1:${appPort}`
    };
  }

  /** Start (or restart) the Bonnyread process on the same port and state. */
  async start() {
    if (this.app && this.app.exitCode === null && this.app.signalCode === null) throw new Error('Bonnyread is already running');
    this.launches++;
    const { bonnyread } = binaries();
    const app = this.launch(bonnyread, [], this.env, `bonnyread-${this.launches}.log`);
    this.app = app.child;
    await waitForStartup(app, 'Bonnyread readiness', async (signal) => {
      const status = await startupStatus(`${this.origin}/readyz`, signal);
      return (status !== undefined && status >= 200 && status < 300) || `/readyz ${status ?? 'did not respond'}`;
    });
  }

  /** SIGKILL the Bonnyread process, as a crash would. */
  async kill() {
    await stop(this.app, 'SIGKILL');
  }

  async logs() {
    const names = ['fixture.log', ...Array.from({ length: this.launches }, (_, i) => `bonnyread-${i + 1}.log`)];
    const parts = await Promise.all(names.map(async (name) =>
      `== ${name}\n${await readFile(join(this.dirs.root, name), 'utf8').catch(() => '(missing)')}`));
    return parts.join('\n');
  }

  async dispose({ keep = false } = {}) {
    await stop(this.app, 'SIGTERM');
    await stop(this.fixture, 'SIGTERM');
    await Promise.all([
      this.nzbfast?.close(), this.radarr?.close(), this.sonarr?.close(), this.tvdb?.close(), this.tmdb?.close()
    ]);
    if (this.dirs && !keep) await rm(this.dirs.root, { recursive: true, force: true });
  }

  private launch(command: string, args: string[], env: NodeJS.ProcessEnv, log: string, stdout?: string): Launch {
    const logPath = join(this.dirs.root, log);
    const output = openSync(logPath, 'w', 0o600);
    let announcement: number | undefined;
    try {
      if (stdout) announcement = openSync(stdout, 'w', 0o600);
      const child = spawn(command, args, { env, stdio: ['ignore', announcement ?? output, output] });
      const launch: Launch = { child, logPath };
      child.on('error', (error: NodeJS.ErrnoException) => {
        const code = error.code;
        launch.spawnError = code === 'ENOENT' || code === 'EACCES' || code === 'ENOEXEC' ? code : 'unknown error';
      });
      return launch;
    } finally {
      if (announcement !== undefined) closeSync(announcement);
      closeSync(output);
    }
  }
}

async function stop(child: ChildProcess | undefined, signal: NodeJS.Signals) {
  if (!child?.pid || exited(child)) return;
  const exit = new Promise((resolve) => child.once('exit', resolve));
  child.kill(signal);
  const timer = setTimeout(() => child.kill('SIGKILL'), 10_000);
  await exit;
  clearTimeout(timer);
}
