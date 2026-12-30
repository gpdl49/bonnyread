import { expect, signIn, test } from './support/fixtures';

test('sets movie minimum availability and restores it after reload', async ({ page, stack }) => {
  await signIn(page, stack);
  await page.getByRole('button', { name: 'Monitor Lantern Harbor' }).click();
  const setting = page.getByLabel('Minimum availability', { exact: true });
  await expect(setting).toHaveValue('released');

  const saved = page.waitForResponse((reply) => reply.request().method() === 'PUT'
    && /\/api\/v1\/items\/\d+\/availability$/.test(new URL(reply.url()).pathname));
  await setting.selectOption('in_cinemas');
  expect((await saved).status()).toBe(204);
  await expect(page.getByRole('region', { name: 'Lantern Harbor' }).getByText('Availability date unknown')).toBeVisible();

  await page.reload();
  await expect(setting).toHaveValue('in_cinemas');
  await expect(page.getByRole('region', { name: 'Wanted movies awaiting availability' })
    .getByText('Availability date unknown')).toBeVisible();
  await expect(page.getByRole('button', { name: 'Search releases' })).toBeEnabled();
});

test('loads only the first waiting-movies page until Show more is clicked', async ({ page, stack }) => {
  await signIn(page, stack);

  // Isolate the initial dashboard refresh from stream-connect refreshes.
  await page.addInitScript(() => {
    Object.defineProperty(window, 'EventSource', { value: undefined, configurable: true });
  });
  const cursors: (string | null)[] = [];
  await page.route('**/api/v1/wanted/missing?*', async (route) => {
    const query = new URL(route.request().url()).searchParams;
    expect(query.get('awaitingAvailability')).toBe('true');
    expect(query.get('mediaKind')).toBe('movie');
    expect(query.get('limit')).toBe('25');
    const cursor = query.get('cursor');
    cursors.push(cursor);
    const id = cursor ? '2' : '1';
    await route.fulfill({ json: {
      items: [{
        itemSlotId: id, itemId: id, titleId: id, slot: 'movie-1080p', itemKind: 'movie', mediaKind: 'movie',
        title: cursor ? 'Second waiting movie' : 'First waiting movie',
        reasons: ['awaiting_availability'], availabilityPending: true, coverage: 'none'
      }],
      nextCursor: cursor ? null : 'waiting-next'
    } });
  });

  await page.reload();
  const waiting = page.getByRole('region', { name: 'Wanted movies awaiting availability' });
  await expect(waiting.getByText('First waiting movie')).toBeVisible();
  const more = waiting.getByRole('button', { name: 'Show more waiting movies' });
  await expect(more).toBeVisible();
  expect(cursors).toEqual([null]);
  await more.click();
  await expect(waiting.getByText('Second waiting movie')).toBeVisible();
  await expect(waiting.getByText('First waiting movie')).toBeVisible();
  await expect(more).toHaveCount(0);
  expect(cursors).toEqual([null, 'waiting-next']);
});
