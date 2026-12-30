import { DatabaseSync } from 'node:sqlite';
import type { Page, Response } from '@playwright/test';
import { tvCategory } from './support/fake-nzbfast';
import { fakeTVIndexer, tvNZB } from './support/fake-tv-indexer';
import { expect, expectAccessible, signIn, test } from './support/fixtures';
import { addHarborSignal, createUser, ownerAPI, saveMetadataKeys, signInAs } from './support/request-catalog';
import type { Stack } from './support/stack';
import { harborSignal } from './support/tv-catalog-fixtures';
import { region } from './support/workflow';

// Search on fulfilment (#96) from the requester's form, against the real
// adapter in the shipped binary. The choice is off by default.
// When it is on, fulfilment queues automatic searches for wanted, aired
// regular episodes in scope.
// Harbor Signal has two aired episodes in season 1 and a separate absolute
// order; only the official season is requested.
test.use({ tvMonitoring: true });

type Indexer = Awaited<ReturnType<typeof fakeTVIndexer>>;
type CreateBody = { searchOnFulfil?: boolean; preset?: string };

// Episode 1's TVDB ID search also offers the season pack. Episode 2 has no releases, so the
// server follows with the same season and episode by title (no TVDB ID).
const episodeSearches = [['', '1', '2', '5000'], [String(harborSignal.id), '1', '1', '5000'], [String(harborSignal.id), '1', '2', '5000']];
const searchDescription = 'When the request is approved and fulfilled, the app searches for aired regular episodes in scope that are still missing.';
const downloadDescription = 'If a release meets the quality profile, the app downloads it automatically.';
const requestSearchSummary = 'Searches aired regular episodes when fulfilled and downloads matching releases.';

async function registerTVIndexer(page: Page, indexer: Indexer) {
  await page.getByRole('link', { name: 'Indexers', exact: true }).click();
  const indexers = region(page, 'Indexers');
  await indexers.getByRole('button', { name: 'Add indexer' }).click();
  await indexers.getByLabel('Name', { exact: true }).fill('Synthetic TV Newznab');
  await indexers.getByLabel('Protocol').selectOption('newznab');
  await indexers.getByLabel('Base URL').fill(indexer.origin);
  await indexers.getByLabel('API key').fill(indexer.key);
  await indexers.getByRole('button', { name: 'Save indexer' }).click();
  await expect(indexers.getByRole('listitem').filter({ hasText: 'Synthetic TV Newznab' })).toBeVisible();
}

/** The TV search rows' states, straight from the SQLite state database. */
function tvSearchStates(stack: Stack) {
  const db = new DatabaseSync(stack.database, { readOnly: true });
  try {
    db.exec('PRAGMA busy_timeout = 5000');
    return (db.prepare('SELECT state FROM tv_searches ORDER BY state').all() as { state: string }[]).map(({ state }) => state);
  } finally {
    db.close();
  }
}

const sorted = (searches: string[][]) => [...searches].sort((a, b) => a.join(':').localeCompare(b.join(':')));

async function openRequests(page: Page) {
  await page.getByRole('link', { name: 'Requests', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'My requests', level: 1 })).toBeVisible();
}

test('approval searches aired episodes and grabs the season pack once after a replayed request', async ({ page, stack, playwright, browser }) => {
  const indexer = await fakeTVIndexer();
  try {
    const owner = await ownerAPI(playwright, stack);
    const requester = await createUser(owner, 'rhea', 'requester');
    await signIn(page, stack);
    await saveMetadataKeys(page, stack);
    await registerTVIndexer(page, indexer);
    await addHarborSignal(page);

    const { context, page: rhea } = await signInAs(browser, stack, requester);
    await openRequests(rhea);
    const discovery = region(rhea, 'Find TV series to request');
    await discovery.getByLabel('Series title').fill(harborSignal.name);
    await discovery.getByRole('button', { name: 'Search TMDb' }).click();
    await discovery.getByRole('list', { name: 'TMDb matches to request' })
      .getByRole('button', { name: `Check ${harborSignal.name} (${harborSignal.year})` }).click();
    const form = region(rhea, `Request ${harborSignal.name}`);
    const search = form.getByRole('checkbox', { name: 'Search when fulfilled' });

    // Off by default, with the scope explained next to the choice.
    await expect(search).not.toBeChecked();
    await expect(search).toHaveAccessibleDescription(`${searchDescription} ${downloadDescription}`);
    await search.check();
    await expectAccessible(rhea, 'TV request form with search on fulfilment');

    // Replay: the first response is lost after the server stored the request;
    // the retry sends the same key and body, including the choice.
    const sent: { key: string; body: CreateBody }[] = [];
    let lost = false;
    const createPath = (url: URL) => url.pathname === '/api/v1/requests';
    await rhea.route(createPath, async (route) => {
      if (route.request().method() !== 'POST') return route.fallback();
      sent.push({ key: route.request().headers()['idempotency-key'] ?? '', body: route.request().postDataJSON() as CreateBody });
      if (lost) return route.fallback();
      lost = true;
      const stored = await route.fetch();
      expect(stored.status()).toBe(201);
      return route.abort('failed');
    });
    await form.getByRole('button', { name: 'Submit request' }).click();
    await expect(form.getByRole('alert')).toBeVisible();
    // The choice survives the failed attempt.
    await expect(search).toBeChecked();
    const replayed = rhea.waitForResponse((response: Response) =>
      response.request().method() === 'POST' && createPath(new URL(response.url())));
    await form.getByRole('button', { name: 'Submit request' }).click();
    const reply = await replayed;
    expect(reply.status()).toBe(201);
    expect(reply.headers()['idempotent-replayed']).toBe('true');
    expect(sent).toHaveLength(2);
    expect(sent[0]!.key).toMatch(/^[a-f0-9]{32}$/);
    expect(sent[1]).toEqual(sent[0]);
    expect(sent[0]!.body).toMatchObject({ preset: 'all', searchOnFulfil: true });
    const created = await reply.json() as { id: string; status: string; searchOnFulfil?: boolean };
    expect(created).toMatchObject({ status: 'pending', searchOnFulfil: true });
    await rhea.unroute(createPath);
    await expect(form.getByRole('status').filter({ hasText: 'Request submitted for approval.' })).toBeVisible();
    // The form resets to the default after a successful submit.
    await expect(search).not.toBeChecked();
    const mine = form.getByRole('list', { name: `Your requests for ${harborSignal.name}` }).getByRole('listitem');
    await expect(mine).toHaveCount(1);
    await expect(mine.getByText(requestSearchSummary)).toBeVisible();

    // A pending request has no search, release fetch or downloader submission.
    expect(indexer.searches).toEqual([]);
    expect(tvSearchStates(stack)).toEqual([]);
    expect(indexer.nzbRequests).toEqual([]);
    expect(stack.nzbfast.adds).toEqual([]);

    // The Owner approves; fulfilment monitors the season and queues the searches.
    await openRequests(page);
    const queued = region(page, 'Requests to review').getByRole('list', { name: 'Requests awaiting review' })
      .getByRole('listitem').filter({ hasText: `Request ${created.id} ` });
    await queued.getByRole('button', { name: `Approve request ${created.id}` }).click();
    await expect(region(page, 'Requests to review').getByRole('status')).toHaveText('Request approved.');
    await expect(queued.getByText('Fulfilled', { exact: true })).toBeVisible();

    // Both episodes are missing, so the pack that covers both wins over the
    // single episode found by the same search.
    await expect.poll(() => tvSearchStates(stack), { timeout: 60_000 }).toEqual(['succeeded', 'succeeded']);
    await expect.poll(() => stack.nzbfast.adds.length, { timeout: 60_000 }).toBe(1);
    expect(stack.nzbfast.adds[0]).toMatchObject({ category: tvCategory, nzb: tvNZB });
    await page.getByRole('link', { name: 'TV', exact: true }).click();
    await region(page, 'TV series').getByRole('button', { name: `Open ${harborSignal.name}` }).click();
    const packs = region(page, 'TV pack reservations').getByRole('list', { name: 'Reservations', exact: true }).locator(':scope > li');
    await expect(packs).toHaveCount(1);
    await expect(packs.getByText('Full season pack', { exact: true })).toBeVisible();
    await expect(packs.getByText('Downloading', { exact: true })).toBeVisible();

    await rhea.reload();
    await openRequests(rhea);
    const own = rhea.getByRole('list', { name: 'Your requests' }).getByRole('listitem');
    await expect(own.getByText('Approved', { exact: true })).toBeVisible();
    await expect(own.getByText(requestSearchSummary)).toBeVisible();
    expect(tvSearchStates(stack)).toEqual(['succeeded', 'succeeded']);
    expect(sorted(indexer.searches)).toEqual(episodeSearches);
    expect(indexer.nzbRequests).toEqual(['pack']);
    expect(stack.nzbfast.adds).toHaveLength(1);
    await context.close();
  } finally {
    await indexer.close();
  }
});

test('left at its default, an auto-approved request is fulfilled without any search', async ({ page, stack }) => {
  const indexer = await fakeTVIndexer();
  try {
    await signIn(page, stack);
    await saveMetadataKeys(page, stack);
    await registerTVIndexer(page, indexer);
    await addHarborSignal(page);

    // The Owner requests from the series page and auto-approves.
    const form = region(page, `Request ${harborSignal.name}`);
    await expect(form.getByRole('checkbox', { name: 'Search when fulfilled' })).not.toBeChecked();
    const created = page.waitForResponse((response) =>
      response.request().method() === 'POST' && new URL(response.url()).pathname === '/api/v1/requests');
    await form.getByRole('button', { name: 'Submit request' }).click();
    const reply = await created;
    expect(reply.status(), await reply.text()).toBe(201);
    expect(reply.request().postDataJSON()).toMatchObject({ searchOnFulfil: false });
    expect(await reply.json()).toMatchObject({ status: 'approved', searchOnFulfil: false });
    await expect(form.getByRole('status').filter({ hasText: 'Request approved and fulfilled.' })).toBeVisible();
    await expect(form.getByText(requestSearchSummary)).toHaveCount(0);

    // Fulfilment monitored both aired episodes in the same transaction that
    // would have queued searches, so none exist now or later.
    const wanted = region(page, 'Wanted episodes');
    await wanted.getByRole('button', { name: 'Reload wanted episodes' }).click();
    await expect(wanted.getByRole('list', { name: 'Wanted episodes list' }).getByRole('listitem')).toHaveCount(2);
    expect(tvSearchStates(stack)).toEqual([]);
    await page.waitForTimeout(3_000);
    expect(tvSearchStates(stack)).toEqual([]);
    expect(indexer.searches).toEqual([]);
    expect(indexer.nzbRequests).toEqual([]);
    expect(stack.nzbfast.adds).toEqual([]);
  } finally {
    await indexer.close();
  }
});
