import { expect, expectAccessible, signIn, test } from './support/fixtures';
import { assertAdvertisedMatchesDrafts, FakeRequests } from './support/fake-requests';
import { region } from './support/workflow';

// Requests that name a discovery result by provider id, against the contract
// stand-in for the request and discovery routes.
test.beforeAll(assertAdvertisedMatchesDrafts);

test('a series outside the library and a movie are requested by TMDb id', async ({ page, stack }) => {
  const fake = new FakeRequests('', () => []);
  fake.discovery = {
    tv: [{ tmdbId: '8101', title: 'Harbor Signal', year: 2024 }],
    movies: [{ tmdbId: '42', title: 'Paper Lighthouse', year: 2023 }, { tmdbId: '44', title: 'Quiet Ledger' }]
  };
  fake.movieQuota = { limit: 5, days: 7, used: 0, remaining: 5, resetsAt: null };
  await fake.install(page);
  await signIn(page, stack);
  const me = await page.request.get(new URL('api/v1/auth/me', page.url()).href);
  fake.userId = (await me.json()).user.id;
  await page.getByRole('link', { name: 'Requests', exact: true }).click();
  const mine = page.getByRole('list', { name: 'Your requests' });

  const tv = region(page, 'Find TV series to request');
  await tv.getByLabel('Series title').fill('Harbor');
  await tv.getByRole('button', { name: 'Search TMDb' }).click();
  // The TV slot also comes from the principal's requestable slots; the check answers for the chosen one.
  const tvSlot = tv.getByLabel('TV slot');
  await expect(tvSlot).toHaveValue('tv-hd');
  await tvSlot.selectOption('tv-uhd');
  await tv.getByRole('button', { name: 'Check Harbor Signal (2024)' }).click();
  await expect.poll(() => fake.calls).toContain('GET /api/v1/discover/tv/8101/request-target');
  const series = region(page, 'Request Harbor Signal (2024)');
  await expect(series.getByText('TV slot: UHD · needs approval')).toBeVisible();
  await series.getByLabel('Include specials').check();
  await series.getByRole('button', { name: 'Submit request' }).click();
  await expect(series.getByRole('status')).toHaveText('Request submitted for approval.');
  expect(fake.createBodies[0]).toEqual({
    target: { provider: 'tmdb', id: '8101', mediaKind: 'tv' }, slotId: 'tv-uhd', preset: 'all', includeSpecials: true, searchOnFulfil: false
  });
  await expect(mine.getByRole('listitem').filter({ hasText: 'Harbor Signal (2024)' })).toBeVisible();

  const movies = region(page, 'Find movies to request');
  await movies.getByRole('button', { name: 'Show movies' }).click();
  // The slot comes from the principal's requestable slots, default first.
  const slot = movies.getByLabel('Movie slot');
  await expect(slot).toHaveValue('movie-1080p');
  await slot.selectOption('movie-2160p');
  await movies.getByRole('button', { name: 'Request Paper Lighthouse (2023)' }).click();
  await expect(movies.getByRole('status')).toHaveText('Paper Lighthouse (2023): Request submitted for approval.');
  expect(fake.createBodies[1]).toEqual({ target: { provider: 'tmdb', id: '42', mediaKind: 'movie' }, slotId: 'movie-2160p', searchOnFulfil: true });
  const row = mine.getByRole('listitem').filter({ hasText: 'Paper Lighthouse (2023)' });
  await expect(row.getByText('1 movie ·')).toBeVisible();

  fake.failNextCreate = { status: 409, code: 'already_in_library', detail: 'This movie is already monitored in this slot.' };
  await movies.getByRole('button', { name: 'Request Quiet Ledger' }).click();
  await expect(movies.getByRole('alert')).toHaveText('Quiet Ledger: This movie is already in the library and monitored.');
  await expect(mine.getByRole('listitem')).toHaveCount(2);
  expect(fake.createKeys).toHaveLength(3);
  await expectAccessible(page, 'provider requests');
});
