import { randomBytes } from 'node:crypto';
import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import { tmdbSeries } from './tv-catalog-fixtures';

const movies = [
  { id: 701, title: 'Depot Lights', release_date: '2012-04-03', runtime: 95 },
  { id: 702, title: 'Depot Lights', release_date: '2024-06-08', runtime: 110 }
];

/** Invented TMDb v3 responses served only to the test's local Go process. */
export class FakeTMDb {
  readonly key = `tmdb-fixture-${randomBytes(12).toString('hex')}`;
  readonly fetchedMovieIds: number[] = [];
  readonly fetchedTVIds: number[] = [];
  private readonly server = createServer((request, response) => {
    if (request.method !== 'GET' || request.headers.authorization !== `Bearer ${this.key}`) {
      response.writeHead(401).end();
      return;
    }
    const url = new URL(request.url ?? '/', 'http://fake');
    if (url.pathname === '/3/search/movie') {
      const results = url.searchParams.get('query') === 'Depot Lights' ? movies : [];
      response.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify({
        page: 1, total_pages: results.length ? 1 : 0, total_results: results.length, results
      }));
      return;
    }
    if (url.pathname === '/3/search/tv') {
      const results = tmdbSeries.filter(({ name }) => name === url.searchParams.get('query'))
        .map(({ id, name, first_air_date }) => ({ id, name, first_air_date }));
      response.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify({
        page: 1, total_pages: results.length ? 1 : 0, total_results: results.length, results
      }));
      return;
    }
    const movie = movies.find(({ id }) => url.pathname === `/3/movie/${id}`);
    if (movie) {
      this.fetchedMovieIds.push(movie.id);
      response.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify(movie));
      return;
    }
    const series = tmdbSeries.find(({ id }) => url.pathname === `/3/tv/${id}`);
    if (series) {
      this.fetchedTVIds.push(series.id);
      response.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify(series));
      return;
    }
    response.writeHead(404).end();
  });

  get origin() {
    return `http://127.0.0.1:${(this.server.address() as AddressInfo).port}`;
  }

  async listen() {
    await new Promise<void>((resolve) => this.server.listen(0, '127.0.0.1', resolve));
  }

  async close() {
    this.server.closeAllConnections();
    await new Promise<void>((resolve) => this.server.close(() => resolve()));
  }
}
