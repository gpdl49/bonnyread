import { randomBytes } from 'node:crypto';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { same } from './fake-nzbfast';

/**
 * A minimal fake of TheTVDB v4 login (POST /v4/login), reached through the
 * test-only BONNYREAD_TVDB_ORIGIN. It accepts one API key and issues an
 * invented per-run bearer; any other key gets 401. `down` makes it answer
 * 503, as an outage would. Responses are invented, not copied from TheTVDB.
 */
export class FakeTVDB {
  /** The key the fake accepts; tests save it through the UI. */
  readonly acceptedKey = `tvdb-accepted-${randomBytes(12).toString('hex')}`;
  /** Bearer tokens issued; none may reach the browser. */
  readonly issued: string[] = [];
  /** Login attempts, recorded without their values: whether the key matched and a PIN was sent. */
  readonly logins: { accepted: boolean; pin: boolean }[] = [];
  down = false;
  private server?: Server;

  get origin() {
    const address = this.server?.address() as AddressInfo | undefined;
    if (!address) throw new Error('fake TVDB is not listening');
    return `http://127.0.0.1:${address.port}`;
  }

  async listen() {
    this.server = createServer((request, response) => {
      const path = new URL(request.url ?? '/', 'http://fake').pathname;
      if (request.method !== 'POST' || path !== '/v4/login') {
        response.writeHead(404).end();
        return;
      }
      let body = '';
      request.setEncoding('utf8');
      request.on('data', (chunk: string) => { body += chunk; });
      request.on('end', () => {
        let payload: { apikey?: unknown; pin?: unknown } = {};
        try { payload = JSON.parse(body); } catch { /* treated as a wrong key */ }
        const accepted = typeof payload.apikey === 'string' && same(payload.apikey, this.acceptedKey);
        this.logins.push({ accepted, pin: typeof payload.pin === 'string' && payload.pin !== '' });
        if (this.down) {
          response.writeHead(503).end();
          return;
        }
        if (!accepted) {
          response.writeHead(401, { 'Content-Type': 'application/json' });
          response.end(JSON.stringify({ status: 'failure', message: 'Unauthorized', data: null }));
          return;
        }
        const token = `tvdb-bearer-${randomBytes(16).toString('hex')}`;
        this.issued.push(token);
        response.writeHead(200, { 'Content-Type': 'application/json' });
        response.end(JSON.stringify({ status: 'success', data: { token } }));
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
}
