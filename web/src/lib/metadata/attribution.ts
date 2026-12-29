import tmdbLogo from './tmdb-logo.svg';

/**
 * The credit each metadata source's terms require (MET-093, MET-094). Every
 * signed-in user sees it, so it ships with the app instead of coming from
 * GET /api/v1/metadata/sources, which needs system:read. Keep the names,
 * links and notices identical to the server's `Info().Attribution`
 * (internal/domain/metadata/tmdb, internal/domain/metadata/tvdb).
 */
export type DataSource = 'tmdb' | 'tvdb';

export type Attribution = {
  name: string;
  url: string;
  notice: string;
  logo?: string;
};

export const attributions: Record<DataSource, Attribution> = {
  tmdb: {
    name: 'TMDB',
    url: 'https://www.themoviedb.org',
    notice: 'This product uses the TMDB API but is not endorsed or certified by TMDB.',
    logo: tmdbLogo
  },
  tvdb: {
    name: 'TheTVDB',
    url: 'https://thetvdb.com',
    notice: 'Metadata provided by TheTVDB. Please consider adding missing information or subscribing.'
  }
};

/** Logos the server may name in `attribution.logoAsset`. */
export const logoAssets: Record<string, string> = { tmdb: tmdbLogo };

/** One line of an item's provenance footer, for example "Episode data: TheTVDB". */
export type Provenance = { label: string; source: DataSource };
