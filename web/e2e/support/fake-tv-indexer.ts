import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import { harborSignal } from './tv-catalog-fixtures';

export const tvReleaseTitles = {
  exact: 'Harbor.Signal.S01E01.1080p.WEB-DL.H264-Synthetic',
  other: 'Harbor.Signal.S01E02.1080p.WEB-DL.H264-Synthetic',
  pack: 'Harbor.Signal.S01.1080p.WEB-DL.H264-Synthetic'
};

export const tvNZB = '<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file><segments><segment>synthetic-harbor-signal-episode</segment></segments></file></nzb>';

export async function fakeTVIndexer() {
  const key = 'synthetic-tv-indexer-canary';
  const searches: string[][] = [];
  const nzbRequests: string[] = [];
  const server = createServer((request, response) => {
    const params = new URL(request.url ?? '/', 'http://fixture').searchParams;
    if (params.get('apikey') !== key) return response.writeHead(401).end();
    response.setHeader('Content-Type', 'application/xml');
    if (params.get('t') === 'caps') {
      return response.end('<caps><limits max="100"/><searching><tv-search available="yes" supportedParams="q,tvdbid,season,ep"/></searching><categories><category id="5000" name="TV"/></categories></caps>');
    }
    if (params.get('t') === 'get') {
      const id = params.get('id') ?? '';
      nzbRequests.push(id);
      if (id !== 'exact') return response.writeHead(404).end();
      return response.end(tvNZB);
    }
    if (params.get('t') !== 'tvsearch') return response.writeHead(400).end();
    const target = ['tvdbid', 'season', 'ep', 'cat'].map((name) => params.get(name) ?? '');
    searches.push(target);
    if (target.join(':') !== `${harborSignal.id}:1:1:5000`) return response.writeHead(400).end();
    // A known size makes acceptance depend on the episode runtime from TheTVDB.
    const items = Object.entries(tvReleaseTitles).map(([id, title]) =>
      `<item><guid>${id}</guid><title>${title}</title><enclosure url="/api?t=get&amp;id=${id}&amp;apikey=${key}" length="1024"/><attr name="category" value="5000"/></item>`);
    response.end(`<rss><channel>${items.join('')}</channel></rss>`);
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  return {
    key,
    searches,
    nzbRequests,
    origin: `http://127.0.0.1:${(server.address() as AddressInfo).port}`,
    async close() {
      server.closeAllConnections();
      await new Promise<void>((resolve) => server.close(() => resolve()));
    }
  };
}
