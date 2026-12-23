import { spawn, type ChildProcess } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { createWriteStream } from 'node:fs';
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
export const fixtureMedia = join(repo, 'internal/fixture/lantern-harbor.mp4');
const adoptionFixture = join(repo, 'testdata/library-adoption/Lantern Harbor (2024)');
const previewFixtures = join(repo, 'testdata/settings-preview');

/** Credential-like values in radarr-hostile.json that must never reach the browser. */
export const hostileRadarrSecrets = [
  'IDXSECRET-91b2c3d4', 'TORSECRET-55aa66bb', 'TOKSECRET-12ab34cd', 'DLSECRET-0a1b2c3d',
  'DLUSER-leaky', 'DLPASS-9z8y7x6w', 'QBPASS-77665544', 'LEAK-URL-PW'
];

export function binaries() {
  const bonnyread = process.env.BONNYREAD_E2E_BONNYREAD;
  const staged = process.env.BONNYREAD_E2E_BONNYREAD_STAGED;
  const fixture = process.env.BONNYREAD_E2E_FIXTURE;
  if (!bonnyread || !staged || !fixture) throw new Error('global setup did not provide the Go binaries');
  return { bonnyread, staged, fixture };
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

async function eventually(check: () => Promise<boolean>, what: string, timeout = 30_000) {
  const until = Date.now() + timeout;
  while (Date.now() < until) {
    if (await check().catch(() => false)) return;
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
  throw new Error(`timed out waiting for ${what}`);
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
  /** Run the stagedrequests build, which serves the draft request routes. */
  private staged = false;

  /** The SQLite state database, for tests that set policy no API exposes yet. */
  get database() {
    return join(this.dirs.state, 'bonnyread.sqlite3');
  }

  /** Every secret the browser must never see, including fixture credentials. */
  get forbidden() {
    return [...Object.values(this.secrets), ...hostileRadarrSecrets, ...(this.tvdb?.issued ?? [])];
  }

  static async create(options: { tvMonitoring?: boolean; stagedRequests?: boolean } = {}) {
    // freePort releases each port before the process binds it, so a parallel
    // worker can take it first. A bind failure retries with fresh ports.
    for (let attempt = 1; ; attempt++) {
      const stack = new Stack();
      stack.staged = Boolean(options.stagedRequests);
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

    const [appPort, fixturePort, nntpPort] = [await freePort(), await freePort(), await freePort()];
    this.origin = `http://127.0.0.1:${appPort}`;
    const fixtureOrigin = `http://127.0.0.1:${fixturePort}`;
    const clean = { PATH: process.env.PATH ?? '/usr/bin:/bin', TMPDIR: this.dirs.tmp, HOME: this.dirs.tmp };
    this.fixture = this.launch(binaries().fixture,
      ['-http', `127.0.0.1:${fixturePort}`, '-nntp', `127.0.0.1:${nntpPort}`, '-origin', fixtureOrigin],
      {
        ...clean,
        BONNYREAD_FIXTURE_INDEXER_KEY: this.secrets.indexer,
        BONNYREAD_FIXTURE_NNTP_USER: 'fixture',
        BONNYREAD_FIXTURE_NNTP_PASSWORD: this.secrets.nntp
      }, 'fixture.log');
    await eventually(async () => (await fetch(`${fixtureOrigin}/livez`)).status === 204, 'fixture providers');

    this.env = {
      ...clean,
      BONNYREAD_STATE_DIR: this.dirs.state,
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
      BOOTSTRAP_OWNER_USERNAME: this.username,
      BOOTSTRAP_OWNER_PASSWORD_FILE: await secretFile('owner-password', this.secrets.owner),
      BONNYREAD_PUBLIC_ORIGIN: this.origin,
      BONNYREAD_LISTEN: `127.0.0.1:${appPort}`
    };
  }

  /** Start (or restart) the Bonnyread process on the same port and state. */
  async start() {
    if (this.app && this.app.exitCode === null && this.app.signalCode === null) throw new Error('Bonnyread is already running');
    this.launches++;
    const { bonnyread, staged } = binaries();
    const app = this.launch(this.staged ? staged : bonnyread, [], this.env, `bonnyread-${this.launches}.log`);
    this.app = app;
    await eventually(async () => {
      if (app.exitCode !== null) throw new Error('exited');
      return (await fetch(`${this.origin}/readyz`)).ok;
    }, 'Bonnyread readiness').catch(async (error) => {
      const log = await readFile(join(this.dirs.root, `bonnyread-${this.launches}.log`), 'utf8').catch(() => '');
      const tail = log.split('\n').slice(-40).join('\n');
      const message = `${error.message}; Bonnyread exit code ${app.exitCode}\n== bonnyread-${this.launches}.log (tail)\n${tail}`;
      if (app.exitCode !== null && /address already in use/.test(log)) throw new PortTakenError(message);
      throw new Error(message);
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

  private launch(command: string, args: string[], env: NodeJS.ProcessEnv, log: string) {
    const output = createWriteStream(join(this.dirs.root, log));
    const child = spawn(command, args, { env, stdio: ['ignore', 'pipe', 'pipe'] });
    child.stdout!.pipe(output);
    child.stderr!.pipe(output);
    return child;
  }
}

async function stop(child: ChildProcess | undefined, signal: NodeJS.Signals) {
  if (!child || child.exitCode !== null || child.signalCode !== null) return;
  const exited = new Promise((resolve) => child.once('exit', resolve));
  child.kill(signal);
  const timer = setTimeout(() => child.kill('SIGKILL'), 10_000);
  await exited;
  clearTimeout(timer);
}
