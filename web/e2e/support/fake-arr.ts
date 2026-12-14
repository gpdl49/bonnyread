import { readFile } from 'node:fs/promises';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { same } from './fake-nzbfast';

/**
 * Serves one testdata/settings-preview fixture as a Radarr or Sonarr origin.
 * Every top-level key of the fixture is a GET path. `replace` swaps fixture
 * placeholders (such as "REDACTED") for per-run canary secrets.
 */
export class FakeArr {
  readonly requests: string[] = [];
  private server?: Server;

  constructor(
    private readonly fixture: string,
    private readonly key: string,
    private readonly replace: Record<string, string> = {}
  ) {}

  get origin() {
    const address = this.server?.address() as AddressInfo | undefined;
    if (!address) throw new Error('fake settings source is not listening');
    return `http://127.0.0.1:${address.port}`;
  }

  async listen() {
    let text = await readFile(this.fixture, 'utf8');
    for (const [from, to] of Object.entries(this.replace)) text = text.replaceAll(from, to);
    const routes: Record<string, unknown> = JSON.parse(text);
    this.server = createServer((request, response) => {
      const path = new URL(request.url ?? '/', 'http://fake').pathname;
      this.requests.push(`${request.method} ${path}`);
      if (!same(String(request.headers['x-api-key'] ?? ''), this.key)) {
        response.writeHead(401).end();
        return;
      }
      if (request.method !== 'GET' || !(path in routes)) {
        response.writeHead(404).end();
        return;
      }
      const body = JSON.stringify(routes[path]);
      response.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' });
      response.end(body);
    });
    await new Promise<void>((resolve) => this.server!.listen(0, '127.0.0.1', resolve));
  }

  async close() {
    const server = this.server;
    if (!server) return;
    server.closeAllConnections();
    await new Promise<void>((resolve) => server.close(() => resolve()));
  }
}
