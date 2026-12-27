import type { Page, Route } from '@playwright/test';
import type { Schema } from '../src/lib/api';
import { fakeTVIndexer, tvSeasonReleaseTitles } from './support/fake-tv-indexer';
import { expect, expectAccessible, expectNoSecrets, test } from './support/fixtures';
import type { Stack } from './support/stack';
import { harborSignal } from './support/tv-catalog-fixtures';
import { openTVLibrary, registerTVIndexer } from './support/tv-library';
import { region } from './support/workflow';

test.use({ tvMonitoring: true });

const seasonSearch = 'Search Season 1 for season recommendations';
const resultsName = `Season recommendations for ${harborSignal.name} · Season 1`;
const seasonPath = /^\/api\/v1\/tv\/series\/\d+\/seasons\/\d+\/searches$/;
const pollPath = /^\/api\/v1\/tv\/season-searches\/[^/]+$/;
const grabPath = /^\/api\/v1\/tv\/season-searches\/[^/]+\/candidates\/[^/]+\/grab$/;

async function addHarborSignal(page: Page) {
  const add = region(page, 'Add TV series');
  await add.getByLabel('TVDB ID').fill(String(harborSignal.id));
  await add.getByRole('button', { name: 'Add by TVDB ID' }).click();
  const open = region(page, 'TV series').getByRole('button', { name: `Open ${harborSignal.name}` });
  await open.click();
  const detail = region(page, harborSignal.name);
  const firstWatch = detail.getByRole('listitem').filter({ hasText: 'First Watch' });
  return { open, detail, firstWatch };
}

async function monitoredSeason(page: Page, stack: Stack) {
  await openTVLibrary(page, stack, false);
  const series = await addHarborSignal(page);
  await series.firstWatch.getByRole('button', { name: 'Monitor First Watch', exact: true }).click();
  await expect(series.firstWatch.getByText('Wanted', { exact: true })).toBeVisible();
  return series;
}

test('previews season recommendations from the real backend without grabbing', async ({ page, stack, network }) => {
  const indexer = await fakeTVIndexer();
  try {
    await openTVLibrary(page, stack, false);
    await registerTVIndexer(page, indexer);
    const { detail, firstWatch } = await addHarborSignal(page);
    const season = region(page, 'Season 1');

    // Eligibility: the season needs a monitored, aired episode first.
    await expect(season.getByText('Monitor an aired episode to search this season.')).toBeVisible();
    await expect(detail.getByRole('button', { name: seasonSearch })).toHaveCount(0);
    await firstWatch.getByRole('button', { name: 'Monitor First Watch', exact: true }).click();
    await expect(season.getByText('Monitor an aired episode to search this season.')).toHaveCount(0);

    const posts: string[] = [];
    page.on('request', (request) => {
      if (request.method() !== 'GET') posts.push(`${request.method()} ${new URL(request.url()).pathname}`);
    });
    const [created] = await Promise.all([
      page.waitForResponse((response) => response.request().method() === 'POST' && seasonPath.test(new URL(response.url()).pathname)),
      detail.getByRole('button', { name: seasonSearch }).click()
    ]);
    expect(created.status()).toBe(202);
    expect(created.request().headers()['idempotency-key']).toMatch(/^[a-f0-9]{32}$/);
    const job: Schema['TVSeasonSearchJob'] = await created.json();
    expect(created.headers()['location']).toBe(`/api/v1/tv/season-searches/${job.id}`);
    await expect(detail.getByRole('button', { name: seasonSearch })).toBeDisabled();

    const results = region(page, resultsName);
    await expect(results.getByRole('heading', { name: resultsName })).toBeFocused();
    await expect(results.getByText('Season recommendations start no download until you grab a recommended pack.')).toBeVisible();
    const coverage = region(page, 'Season coverage');
    await expect(coverage).toContainText('1 recommended release would fill or upgrade E01.');
    await expect(coverage).toContainText('Every wanted episode is covered by the recommendation.');

    const outcomes = results.getByRole('list', { name: 'Indexer outcomes' }).getByRole('listitem').filter({ hasText: 'Indexer' });
    await expect(outcomes).toHaveCount(1);
    await expect(outcomes.first().getByText('Searched', { exact: true })).toBeVisible();
    await expect(outcomes.first().getByText('3 results', { exact: true })).toBeVisible();

    const candidates = outcomes.first().getByRole('list', { name: /^Season candidates from / }).locator(':scope > li');
    await expect(candidates).toHaveCount(3);
    // The recommended pick is listed first.
    const pick = candidates.first();
    await expect(pick.getByText(tvSeasonReleaseTitles.exact, { exact: true })).toBeVisible();
    for (const text of ['Accepted', 'Recommended', 'Rank #1', 'Covers E01', 'Gain E01']) {
      await expect(pick.getByText(text, { exact: true })).toBeVisible();
    }
    const pack = candidates.filter({ hasText: tvSeasonReleaseTitles.pack });
    for (const text of ['Rejected', 'Full season', 'Covers E01, E02', 'Gain none']) {
      await expect(pack.getByText(text, { exact: true })).toBeVisible();
    }
    await expect(pack.getByRole('list', { name: 'Evaluation findings' })).toContainText('NotMonitored · fail');
    await expect(pack.getByText('Recommended', { exact: true })).toHaveCount(0);
    const other = candidates.filter({ hasText: tvSeasonReleaseTitles.other });
    await expect(other.getByRole('list', { name: 'Evaluation findings' })).toContainText('UnknownRuntime · fail');

    // The UI matches the stored preview, which carries no download links.
    const polled = await page.request.get(`/api/v1/tv/season-searches/${job.id}`);
    const body: Schema['TVSeasonSearchJob'] = await polled.json();
    expect(body.state).toBe('succeeded');
    const selected = body.result!.indexers.flatMap(({ candidates: list }) => list.filter(({ selected: chosen }) => chosen));
    expect(selected.map(({ title, gain, rank }) => ({ title, gain, rank }))).toEqual([{ title: tvSeasonReleaseTitles.exact, gain: [1], rank: 1 }]);
    expect(JSON.stringify(body)).not.toMatch(/t=get|apikey|https?:/);

    // Read-only: no grab control, no NZB fetch, no download client submission.
    await expect(results.getByRole('button')).toHaveText(['Search season again']);
    await expect(detail.getByRole('button', { name: /^Grab / })).toHaveCount(0);
    expect(posts).toEqual([`POST ${new URL(created.url()).pathname}`]);
    expect(indexer.searches).toEqual([[String(harborSignal.id), '1', '', '5000']]);
    expect(indexer.nzbRequests).toEqual([]);
    expect(stack.nzbfast.adds).toEqual([]);
    const downloads: Schema['TVDownloads'] = await (await page.request.get('/api/v1/tv/downloads')).json();
    expect(downloads.items).toEqual([]);
    await expectAccessible(page, 'TV season recommendations');
    await expectNoSecrets(page, network, [...stack.forbidden, indexer.key, stack.tvdb.acceptedKey]);
  } finally {
    await indexer.close();
  }
});

test('polls queued and running jobs, reports scope and indexer outcomes, and refuses ineligible seasons', async ({ page, stack, network }) => {
  const { detail } = await monitoredSeason(page, stack);
  const results = region(page, resultsName);
  const keys: string[] = [];
  let create: (route: Route) => Promise<void>;
  await page.route((url) => seasonPath.test(url.pathname), (route) => {
    keys.push(route.request().headers()['idempotency-key']!);
    return create(route);
  });
  const states: Schema['TVSeasonSearchJob'][] = [];
  const polls: string[] = [];
  await page.route((url) => pollPath.test(url.pathname), (route) => {
    polls.push(new URL(route.request().url()).pathname);
    const next = states.length > 1 ? states.shift()! : states[0]!;
    return route.fulfill({ json: next });
  });

  // An ineligible season is refused without polling or leaking the server's diagnostic.
  const diagnostic = 'synthetic-private-placement-diagnostic';
  create = (route) => route.fulfill({ status: 409, contentType: 'application/problem+json', json: { code: 'conflict', detail: diagnostic } });
  await detail.getByRole('button', { name: seasonSearch }).click();
  await expect(results.getByRole('alert')).toHaveText(
    'This season is not eligible for a season search. It needs standard, verified numbering and at least one monitored, aired episode in the TV library.');
  await expect(results.getByText(diagnostic)).toHaveCount(0);
  expect(polls).toEqual([]);

  // Out-of-scope placements look like missing ones.
  create = (route) => route.fulfill({ status: 403, contentType: 'application/problem+json', json: { code: 'forbidden', detail: diagnostic } });
  await results.getByRole('button', { name: 'Search season again' }).click();
  await expect(results.getByRole('alert')).toHaveText('This action is unavailable or outside your access.');

  // Queued, then running, then succeeded with a mix of indexer outcomes.
  const indexerIds = ['0193b0c4-0000-7000-8000-000000000001', '0193b0c4-0000-7000-8000-000000000002',
    '0193b0c4-0000-7000-8000-000000000003', '0193b0c4-0000-7000-8000-000000000004'];
  const finding: Schema['EvaluationFinding'] = { stage: 'selection', code: 'SelectionFallback', outcome: 'pass' };
  const result: Schema['TVSeasonRecommendations'] = { indexers: [
    { indexerId: indexerIds[0]!, outcome: 'ok', count: 2, candidates: [
      { id: 'alt', title: 'Synthetic.Season.Alternative', verdict: 'accept', episodes: [1, 2], gain: [1], fullSeason: true,
        selected: false, fallback: true, rank: 2, selectionFallback: false, findings: [] },
      { id: 'pick', title: 'Synthetic.Season.Pick', verdict: 'accept', episodes: [1], gain: [1], fullSeason: false,
        selected: true, fallback: false, rank: 1, selectionFallback: true, findings: [finding] }
    ] },
    { indexerId: indexerIds[1]!, outcome: 'budget_denied', count: 0, reason: 'query_budget', retryAt: '2030-01-01T00:00:00Z', candidates: [] },
    { indexerId: indexerIds[2]!, outcome: 'error', count: 0, errorClass: 'timeout', candidates: [] },
    { indexerId: indexerIds[3]!, outcome: 'skipped', count: 0, reason: 'facet_unavailable', candidates: [] }
  ] };
  states.push({ id: '41', state: 'queued' }, { id: '41', state: 'running' }, { id: '41', state: 'succeeded', result });
  create = (route) => route.fulfill({ status: 202, headers: { Location: '/api/v1/tv/season-searches/41' }, json: { id: '41', state: 'queued' } });
  await results.getByRole('button', { name: 'Search season again' }).click();
  await expect(results.getByRole('status').filter({ hasText: /^Season search queued…$|^Searching indexers for this season…$/ })).toBeVisible();
  await expect(results.getByText('Searching indexers for this season…')).toBeVisible();
  const coverage = region(page, 'Season coverage');
  await expect(coverage).toContainText('1 recommended release would fill or upgrade E01.');
  await expect(coverage).toContainText('Every wanted episode is covered by the recommendation.');
  const deadline = results.locator('time').first();
  const until = Date.parse((await deadline.getAttribute('datetime'))!);
  expect(until - Date.now()).toBeGreaterThan(59 * 60_000);
  expect(until - Date.now()).toBeLessThanOrEqual(60 * 60_000);

  const outcome = (id: string) => results.getByRole('list', { name: 'Indexer outcomes' }).locator(':scope > li').filter({ hasText: id });
  const picks = outcome(indexerIds[0]!).getByRole('list', { name: `Season candidates from ${indexerIds[0]}` }).locator(':scope > li');
  await expect(picks.first()).toContainText('Synthetic.Season.Pick');
  await expect(picks.first()).toContainText('Chosen by the bounded fallback selector.');
  await expect(picks.nth(1)).toContainText('Synthetic.Season.Alternative');
  await expect(picks.nth(1).getByText('Alternative', { exact: true })).toBeVisible();
  await expect(picks.nth(1).getByText('Rank #2', { exact: true })).toBeVisible();
  await expect(outcome(indexerIds[1]!)).toContainText('Budget exhausted');
  await expect(outcome(indexerIds[1]!)).toContainText('Reason query_budget');
  await expect(outcome(indexerIds[1]!).locator('time')).toHaveAttribute('datetime', '2030-01-01T00:00:00Z');
  await expect(outcome(indexerIds[2]!)).toContainText('Failed');
  await expect(outcome(indexerIds[2]!)).toContainText('Class timeout');
  await expect(outcome(indexerIds[3]!)).toContainText('Skipped');
  await expect(outcome(indexerIds[3]!)).toContainText('Reason facet_unavailable');
  await expectAccessible(page, 'TV season recommendation outcomes');
  // Polling stops once the job completes.
  const settled = polls.length;
  expect(settled).toBeGreaterThanOrEqual(2);
  await page.waitForTimeout(4500);
  expect(polls.length).toBe(settled);

  // Uncovered wanted episodes are listed when no pick fills them.
  states.length = 0;
  states.push({ id: '42', state: 'succeeded', result: { indexers: [{ ...result.indexers[0]!, candidates: [] }] } });
  create = (route) => route.fulfill({ status: 202, json: { id: '42', state: 'succeeded' } });
  await results.getByRole('button', { name: 'Search season again' }).click();
  await expect(coverage).toContainText('No release is recommended for this season.');
  await expect(coverage).toContainText('Wanted episodes left uncovered: E01.');

  // A failed job is reported and not polled further.
  states.length = 0;
  states.push({ id: '43', state: 'failed' });
  create = (route) => route.fulfill({ status: 202, json: { id: '43', state: 'queued' } });
  await results.getByRole('button', { name: 'Search season again' }).click();
  await expect(results.getByRole('alert')).toHaveText('The season search failed. Search the season again to retry.');

  // A server error keeps the idempotency key for the retry; a new search after success gets a new key.
  create = (route) => route.fulfill({ status: 503, contentType: 'application/problem+json', json: { code: 'unavailable', detail: diagnostic } });
  await results.getByRole('button', { name: 'Search season again' }).click();
  await expect(results.getByRole('alert')).toHaveText('Could not start a season search. Try again.');
  await results.getByRole('button', { name: 'Search season again' }).click();
  await expect(results.getByRole('alert')).toHaveText('Could not start a season search. Try again.');
  expect(keys.at(-1)).toBe(keys.at(-2));
  expect(new Set(keys.slice(2, 5)).size).toBe(3);
  await expect(detail.getByRole('button', { name: /^Grab / })).toHaveCount(0);
  await expect(page.getByText(diagnostic)).toHaveCount(0);
  await expectNoSecrets(page, network, stack.forbidden);
});

test('grabs a recommended season pack once and reports refusals', async ({ page, stack, network }) => {
  const { detail } = await monitoredSeason(page, stack);
  const results = region(page, resultsName);
  const pack: Schema['TVSeasonCandidate'] = { id: 'synthetic-pack', title: 'Synthetic.Season.Pack', verdict: 'accept',
    episodes: [1, 2], gain: [1], fullSeason: true, selected: true, fallback: false, rank: 1, selectionFallback: false, findings: [] };
  const single: Schema['TVSeasonCandidate'] = { ...pack, id: 'synthetic-single', title: 'Synthetic.Season.Single',
    episodes: [1], fullSeason: false, rank: 2 };
  const rejected: Schema['TVSeasonCandidate'] = { ...pack, id: 'synthetic-rejected', title: 'Synthetic.Season.Rejected',
    verdict: 'reject', selected: false, rank: undefined };
  const result: Schema['TVSeasonRecommendations'] = { indexers: [
    { indexerId: '0193b0c4-0000-7000-8000-000000000001', outcome: 'ok', count: 3, candidates: [pack, single, rejected] }
  ] };
  let jobId = '61';
  await page.route((url) => seasonPath.test(url.pathname), (route) => route.fulfill({ status: 202, json: { id: jobId, state: 'queued' } }));
  await page.route((url) => pollPath.test(url.pathname), (route) => route.fulfill({ json: { id: jobId, state: 'succeeded', result } }));
  const reservation: Schema['TVPackReservation'] = {
    id: '0193b0c4-0000-7000-8000-0000000000aa', createdAt: '2026-12-01T08:30:00Z', titleSlotId: '11', seasonId: '22',
    rootFolderId: 'synthetic-root', fullSeason: true, phase: 'prepared', version: 1,
    heldClaims: [{ episode: 1, itemSlotId: '301', gain: true }], coveredEpisodes: [2]
  };
  const grabs: { path: string; key: string }[] = [];
  let reply: (route: Route) => Promise<void> = (route) => route.fulfill({ status: 202, json: reservation });
  await page.route((url) => grabPath.test(url.pathname), (route) => {
    grabs.push({ path: new URL(route.request().url()).pathname, key: route.request().headers()['idempotency-key']! });
    return reply(route);
  });

  await detail.getByRole('button', { name: seasonSearch }).click();
  const candidates = results.getByRole('list', { name: /^Season candidates from / }).locator(':scope > li');
  await expect(candidates).toHaveCount(3);
  // Only the recommended, accepted pack can be grabbed.
  await expect(results.getByRole('button', { name: 'Grab season pack' })).toHaveCount(1);
  const packCard = candidates.filter({ hasText: 'Synthetic.Season.Pack' });
  await packCard.getByRole('button', { name: 'Grab season pack' }).click();
  await expect(results.getByRole('status').filter({ hasText: 'Season pack grabbed.' })).toBeVisible();
  await expect(packCard).toContainText(`Grabbed as reservation ${reservation.id}.`);
  await expect(results.getByRole('button', { name: 'Grab season pack' })).toHaveCount(0);
  expect(grabs).toEqual([{ path: '/api/v1/tv/season-searches/61/candidates/synthetic-pack/grab', key: expect.stringMatching(/^[a-f0-9]{32}$/) }]);
  await expectAccessible(page, 'TV season pack grabbed');

  // A refused grab explains why without leaking the server's diagnostic.
  const diagnostic = 'synthetic-private-claim-diagnostic';
  jobId = '62';
  reply = (route) => route.fulfill({ status: 409, contentType: 'application/problem+json', json: { code: 'conflict', detail: diagnostic } });
  await results.getByRole('button', { name: 'Search season again' }).click();
  await results.getByRole('button', { name: 'Grab season pack' }).click();
  await expect(results.getByRole('alert')).toHaveText(
    'This season pack can no longer be grabbed: the offer changed or another download holds one of its episodes. Search the season again.');

  // An expired search drops the results.
  reply = (route) => route.fulfill({ status: 422, contentType: 'application/problem+json',
    json: { code: 'search_expired', detail: 'Season search results have expired.' } });
  await results.getByRole('button', { name: 'Grab season pack' }).click();
  await expect(results.getByRole('alert')).toHaveText('Season recommendations expired after 60 minutes. Search the season again.');
  expect(grabs.map(({ path }) => path.split('/')[5])).toEqual(['61', '62', '62']);
  await expect(page.getByText(diagnostic)).toHaveCount(0);
  expect(stack.nzbfast.adds).toEqual([]);
  await expectNoSecrets(page, network, stack.forbidden);
});

test('expires season recommendations after 60 minutes', async ({ page, stack }) => {
  await page.clock.install();
  const { detail } = await monitoredSeason(page, stack);
  const results = region(page, resultsName);
  let expired = false;
  const polls: string[] = [];
  await page.route((url) => seasonPath.test(url.pathname), (route) => route.fulfill({ status: 202, json: { id: '51', state: 'queued' } }));
  await page.route((url) => pollPath.test(url.pathname), (route) => {
    polls.push(route.request().url());
    if (expired) {
      return route.fulfill({ status: 422, contentType: 'application/problem+json',
        json: { code: 'search_expired', detail: 'Season search results have expired.' } });
    }
    return route.fulfill({ json: { id: '51', state: 'running' } });
  });

  // The server reports expiry while polling.
  await detail.getByRole('button', { name: seasonSearch }).click();
  await expect(results.getByText('Searching indexers for this season…')).toBeVisible();
  expired = true;
  await page.clock.runFor(2500);
  await expect(results.getByRole('alert')).toHaveText('Season recommendations expired after 60 minutes. Search the season again.');
  const stopped = polls.length;
  await page.clock.runFor(6000);
  expect(polls.length).toBe(stopped);

  // After two minutes the page stops polling and offers a manual check.
  expired = false;
  await results.getByRole('button', { name: 'Search season again' }).click();
  await expect(results.getByText('Searching indexers for this season…')).toBeVisible();
  await page.clock.runFor(125_000);
  await expect(results.getByRole('status')).toHaveText('Season search is still running. Check again for results.');
  const idle = polls.length;
  await page.clock.runFor(10_000);
  expect(polls.length).toBe(idle);
  await results.getByRole('button', { name: 'Check season search' }).click();
  await expect.poll(() => polls.length).toBe(idle + 1);

  // The browser drops results once the 60-minute window has passed, without asking the server.
  await page.clock.fastForward('01:00:00');
  await page.clock.runFor(2500);
  await expect(results.getByRole('alert')).toHaveText('Season recommendations expired after 60 minutes. Search the season again.');
  expect(polls.length).toBe(idle + 1);
});

test('hides season search without search access, a server contract or standard numbering', async ({ page, stack }) => {
  let advertise = false;
  let allowSearch = true;
  await page.route('**/api/v1/openapi.json', async (route) => {
    const live = await route.fetch();
    const spec = await live.json();
    if (!advertise) delete spec.paths['/api/v1/tv/series/{seriesId}/seasons/{seasonId}/searches'];
    await route.fulfill({ response: live, json: spec });
  });
  await page.route('**/api/v1/auth/me', async (route) => {
    if (allowSearch) return route.continue();
    const live = await route.fetch();
    const principal: Schema['Principal'] = await live.json();
    await route.fulfill({ response: live, json: { ...principal, permissions: ['library:read', 'activity:read'] } });
  });
  const { open, detail } = await monitoredSeason(page, stack);
  const button = detail.getByRole('button', { name: seasonSearch });
  const reopen = async () => {
    await page.getByRole('link', { name: 'Movie', exact: true }).click();
    await page.getByRole('link', { name: 'TV', exact: true }).click();
    await open.click();
    await expect(detail.getByRole('heading', { name: 'Season 1' })).toBeVisible();
  };
  await expect(detail.getByText('First Watch', { exact: true })).toBeVisible();
  await expect(button).toHaveCount(0);

  advertise = true;
  allowSearch = false;
  await reopen();
  await expect(button).toHaveCount(0);
  allowSearch = true;
  await reopen();
  await expect(button).toBeVisible();

  // Daily numbering cannot be searched as a standard season.
  const choose = region(page, 'Series type').getByRole('form', { name: 'Choose series type' });
  await choose.getByLabel('Daily').check();
  await choose.getByRole('button', { name: 'Save series type' }).click();
  await expect(detail.getByText('Daily numbering selected. Files already in the library keep their names.')).toBeVisible();
  await expect(button).toHaveCount(0);
  await expect(region(page, 'Season 1').getByText('Season search is available for standard numbering only.')).toBeVisible();
});
