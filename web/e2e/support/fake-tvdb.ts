import { randomBytes } from 'node:crypto';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { same } from './fake-nzbfast';
import { ambiguousIMDbID, eveningAtlas, harborSignal, morningLedger } from './tv-catalog-fixtures';

/**
 * A fake of TheTVDB v4 login and catalog reads, reached through the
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
  /** Authenticated catalog requests made by the Go process. */
  readonly catalogRequests: string[] = [];
  /** The later Harbor Signal snapshot moves one episode and adds another. */
  harborSignalRefreshed = false;
  down = false;
  private server?: Server;

  get origin() {
    const address = this.server?.address() as AddressInfo | undefined;
    if (!address) throw new Error('fake TVDB is not listening');
    return `http://127.0.0.1:${address.port}`;
  }

  async listen() {
    this.server = createServer((request, response) => {
      const url = new URL(request.url ?? '/', 'http://fake');
      const path = url.pathname;
      if (request.method === 'GET') {
        if (this.down) {
          response.writeHead(503).end();
          return;
        }
        if (!this.issued.some((token) => request.headers.authorization === `Bearer ${token}`)) {
          response.writeHead(401).end();
          return;
        }
        const data = catalogResponse(url, this.harborSignalRefreshed);
        this.catalogRequests.push(path + url.search);
        if (data === undefined) {
          response.writeHead(404).end();
          return;
        }
        response.writeHead(200, { 'Content-Type': 'application/json' });
        response.end(JSON.stringify({ status: 'success', data }));
        return;
      }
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

function catalogResponse(url: URL, refreshed: boolean) {
  if (url.pathname === `/v4/search/remoteid/${ambiguousIMDbID}`) {
    return [harborSignal, eveningAtlas].map(({ id, name }) => ({ series: { id, name } }));
  }
  const series = [harborSignal, eveningAtlas, morningLedger].find(({ id }) => url.pathname === `/v4/series/${id}/extended`);
  if (series) return series;
  if (url.searchParams.get('page') !== '0') return;
  if (url.pathname === `/v4/series/${harborSignal.id}/episodes/default`) {
    return { series: { id: harborSignal.id }, episodes: [
      { id: 9301, seriesId: harborSignal.id, name: 'First Watch', seasonNumber: 1, number: refreshed ? 3 : 1, aired: '2024-07-15', runtime: 42 },
      { id: 9302, seriesId: harborSignal.id, name: 'Change of Tide', seasonNumber: 1, number: 2, aired: '2024-11-04' },
      ...(refreshed ? [{ id: 9303, seriesId: harborSignal.id, name: 'Third Light', seasonNumber: 1, number: 1, aired: '2025-01-09' }] : [])
    ] };
  }
  if (url.pathname === `/v4/series/${harborSignal.id}/episodes/absolute`) {
    return { series: { id: harborSignal.id }, episodes: [
      { id: 9301, seasonNumber: 1, number: 1 }, { id: 9302, seasonNumber: 1, number: 2 },
      ...(refreshed ? [{ id: 9303, seasonNumber: 1, number: 3 }] : [])
    ] };
  }
  if (url.pathname === `/v4/series/${morningLedger.id}/episodes/default`) {
    const first = Date.parse(`${morningLedger.opening.airDate}T00:00:00Z`);
    return { series: { id: morningLedger.id }, episodes: Array.from({ length: morningLedger.episodes }, (_, index) => ({
      id: 9400 + index, seriesId: morningLedger.id, seasonNumber: 2025, number: index + 1, runtime: 42,
      name: index === 0 ? morningLedger.opening.name : `Ledger Day ${index + 1}`,
      aired: new Date(first + index * 86_400_000).toISOString().slice(0, 10)
    })) };
  }
  if (url.pathname === `/v4/series/${eveningAtlas.id}/episodes/default`) {
    return { series: { id: eveningAtlas.id }, episodes: [
      { id: 9311, seriesId: eveningAtlas.id, name: 'The Last Map', seasonNumber: 1, number: 1, aired: '2022-03-14' }
    ] };
  }
}
