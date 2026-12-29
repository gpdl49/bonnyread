import { randomUUID, timingSafeEqual } from 'node:crypto';
import { copyFile, mkdir } from 'node:fs/promises';
import { createServer, type IncomingMessage, type Server, type ServerResponse } from 'node:http';
import type { AddressInfo } from 'node:net';
import { join } from 'node:path';

// The NZBFast v1.11.0 native API subset Bonnyread uses (internal/domain/downloads/nzbfast).
// The real downloader is an external binary, so the browser suite drives this
// in-process fake. Downloads stay queued until the test calls complete(), so
// each test controls when the import may start.

export const category = 'bonnyread-movies';
export const tvCategory = 'bonnyread-tv';

type QueueRow = { id: string; marker: string; category: string };
type HistoryRow = QueueRow & { storage: string };

export class FakeNZBFast {
  readonly adds: (QueueRow & { nzb: string })[] = [];
  private queue: QueueRow[] = [];
  private history: HistoryRow[] = [];
  private server?: Server;

  constructor(
    private readonly key: string,
    private readonly downloads: string,
    private readonly media: string,
    private readonly categories: readonly string[] = [category]
  ) {}

  get origin() {
    const address = this.server?.address() as AddressInfo | undefined;
    if (!address) throw new Error('fake NZBFast is not listening');
    return `http://127.0.0.1:${address.port}`;
  }

  async listen() {
    this.server = createServer((request, response) => {
      this.handle(request, response).catch(() => {
        if (!response.headersSent) response.writeHead(500);
        response.end();
      });
    });
    await new Promise<void>((resolve) => this.server!.listen(0, '127.0.0.1', resolve));
  }

  async close() {
    const server = this.server;
    if (!server) return;
    server.closeAllConnections();
    await new Promise<void>((resolve) => server.close(() => resolve()));
  }

  queued() {
    return [...this.queue];
  }

  /** Finish one queued download: place the payload and move the row to history. */
  async complete(id = this.queue[0]?.id, filename = 'Lantern Harbor (2024).mp4') {
    const row = this.queue.find((entry) => entry.id === id);
    if (!row) throw new Error('no queued NZBFast download to complete');
    const storage = join(this.downloads, row.category, row.marker);
    await mkdir(storage, { recursive: true });
    await copyFile(this.media, join(storage, filename));
    this.queue = this.queue.filter((entry) => entry !== row);
    this.history.push({ ...row, storage });
  }

  private async handle(request: IncomingMessage, response: ServerResponse) {
    const body = await read(request);
    const url = new URL(request.url ?? '/', 'http://fake');
    const key = String(request.headers['x-api-key'] ?? '');
    if (url.pathname !== '/api' || !same(key, this.key)) {
      return json(response, 403, { status: false, error: 'API Key Incorrect' });
    }
    const mode = url.searchParams.get('mode');
    switch (mode) {
      case 'version':
        return json(response, 200, { nzbfast: '1.11.0' });
      case 'get_config':
        return json(response, 200, { config: { nzbfast: this.settings() } });
      case 'addfile': {
        const marker = url.searchParams.get('nzbname') ?? '';
        const requestedCategory = url.searchParams.get('cat') ?? '';
        if (request.method !== 'POST' || !marker || body.length === 0 ||
            !this.categories.includes(requestedCategory)) {
          return json(response, 200, { status: false, nzo_ids: [] });
        }
        const form = await new Response(new Uint8Array(body), {
          headers: { 'Content-Type': request.headers['content-type'] ?? '' }
        }).formData();
        const nzb = form.get('nzbfile');
        if (!nzb || typeof nzb === 'string' || !nzb.size) {
          return json(response, 200, { status: false, nzo_ids: [] });
        }
        const row = { id: `SABnzbd_nzo_${randomUUID().slice(0, 8)}`, marker, category: requestedCategory };
        this.adds.push({ ...row, nzb: await nzb.text() });
        this.queue.push(row);
        return json(response, 200, { status: true, nzo_ids: [row.id], held: [] });
      }
      case 'queue': {
        const slots = this.queue.map((row) => ({
          nzo_id: row.id, name: row.marker, filename: row.marker, status: 'Downloading', held_for: ''
        }));
        return json(response, 200, { queue: { slots, noofslots: slots.length, noofslots_total: slots.length } });
      }
      case 'history': {
        let rows = this.history;
        if (request.method === 'POST') {
          const ids = String(JSON.parse(body.toString() || '{}').nzo_ids ?? '').split(',');
          rows = rows.filter((row) => ids.includes(row.id));
        } else {
          const search = url.searchParams.get('search') ?? '';
          rows = rows.filter((row) => row.marker.includes(search));
        }
        const slots = rows.map((row) => ({
          nzo_id: row.id, name: row.marker, status: 'Completed', storage: row.storage,
          move_pending: false, move_failed: '', move_split: '', password_required: false,
          unpack_blocked_by: '', auto_retry_at: null
        }));
        return json(response, 200, { history: { slots, noofslots: slots.length } });
      }
      default:
        return json(response, 200, { status: false, error: 'unsupported mode' });
    }
  }

  private settings() {
    const disabled = Object.fromEntries([
      'auto_rename', 'rename_junk', 'rename_media_only', 'rename_from_nzb', 'early_file_publish',
      'write_through', 'heal_auto', 'refeed_nzb', 'alt_auto_search', 'alt_auto_switch',
      'identity_lookup', 'index_enabled', 'spot_enabled', 'watchlist_external'
    ].map((name) => [name, false]));
    return {
      ...disabled,
      out_dir: this.downloads,
      categories: this.categories.join(','),
      cat_meta: Object.fromEntries(this.categories.map((dir) => [dir, { dir, nzb_name: false }])),
      smart_folders: [], library_cats: [], move_completed: '', move_completed_cats: '',
      write_through_cats: '', pre_queue_script: '', script: '', dupe_action: 'pause',
      dupe_scope: 'exact', history_keep_count: 0, history_keep_secs: 0
    };
  }
}

async function read(request: IncomingMessage) {
  const chunks: Buffer[] = [];
  for await (const chunk of request) chunks.push(chunk as Buffer);
  return Buffer.concat(chunks);
}

function json(response: ServerResponse, status: number, value: unknown) {
  const body = JSON.stringify(value);
  response.writeHead(status, { 'Content-Type': 'application/json', 'Content-Length': Buffer.byteLength(body) });
  response.end(body);
}

export function same(value: string, expected: string) {
  const left = Buffer.from(value);
  const right = Buffer.from(expected);
  return left.length === right.length && timingSafeEqual(left, right);
}
