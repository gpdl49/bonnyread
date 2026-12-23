// Invented records for the TV catalog browser tests.
export const harborSignal = {
  id: 9101,
  name: 'Harbor Signal',
  year: '2024',
  firstAired: '2024-07-15',
  airsTime: '23:30',
  originalCountry: 'usa',
  originalLanguage: 'eng',
  defaultSeasonType: 1,
  seasons: [
    { id: 9201, number: 1, name: 'Season 1', type: { id: 1, type: 'official' } },
    { id: 9202, number: 1, type: { id: 3, type: 'absolute' } }
  ]
};

export const eveningAtlas = {
  id: 9102,
  name: 'Evening Atlas',
  year: '2022',
  firstAired: '2022-03-14',
  airsTime: '18:00',
  originalCountry: 'usa',
  originalLanguage: 'eng',
  defaultSeasonType: 1,
  seasons: [{ id: 9211, number: 1, type: { id: 1, type: 'official' } }]
};

// A year-numbered series with more than 100 episodes in one season, so the
// daily heuristic suggests the daily series type.
export const morningLedger = {
  id: 9103,
  name: 'Morning Ledger',
  year: '2025',
  firstAired: '2025-01-01',
  airsTime: '07:00',
  originalCountry: 'usa',
  originalLanguage: 'eng',
  defaultSeasonType: 1,
  seasons: [{ id: 9221, number: 2025, name: '2025', type: { id: 1, type: 'official' } }],
  // The first episode is searched by its local air date.
  opening: { name: 'Opening Bell', airDate: '2025-01-01' },
  episodes: 101
};

export const ambiguousIMDbID = 'tt0081020';

export const tmdbSeries = [
  { id: 8101, name: harborSignal.name, first_air_date: harborSignal.firstAired, external_ids: { tvdb_id: harborSignal.id } },
  { id: 8102, name: eveningAtlas.name, first_air_date: eveningAtlas.firstAired, external_ids: { imdb_id: ambiguousIMDbID } }
];
