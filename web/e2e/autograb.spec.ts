import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import { join } from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { expect, expectAccessible, expectNoSecrets, signIn, test } from './support/fixtures';
import type { Stack } from './support/stack';
import { region } from './support/workflow';

// Synthetic release; the title is invented for this test.
const title = 'Lantern.Harbor.2024.1080p.WEB-DL.H264-Courier';
const size = 4 * 1024 ** 3;
const delaySeconds = 20;

const nzb = `<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
  <file poster="Synthetic &lt;synthetic@bonnyread.invalid&gt;" date="1734004800" subject="Synthetic - &quot;lantern.mp4&quot; yEnc (1/1)">
    <groups><group>alt.binaries.synthetic</group></groups>
    <segments><segment bytes="1024" number="1">synthetic-autograb@bonnyread.invalid</segment></segments>
  </file>
</nzb>
`;

/**
 * Make every RSS schedule due now. The shortest RSS interval is ten minutes,
 * so the test stops Bonnyread, moves the schedule into the past and restarts
 * it; the dispatcher runs on start and polls the indexer at once. A graceful
 * stop hands back River leadership, so the restarted process leads at once.
 */
async function pollRSSNow(stack: Stack) {
  const app = stack['app'];
  if (app && app.exitCode === null && app.signalCode === null) {
    const exited = new Promise((resolve) => app.once('exit', resolve));
    app.kill('SIGTERM');
    await exited;
  }
  const db = new DatabaseSync(join(stack.dirs.state, 'bonnyread.sqlite3'));
  try {
    // Keep the stored datetime format; only the year moves into the past.
    const moved = db.prepare("UPDATE indexer_schedules SET next_at = '2000' || substr(next_at, 5)").run();
    expect(moved.changes).toBe(1);
  } finally {
    db.close();
  }
  await stack.start();
}

test('an RSS release is held by the slot delay, then grabbed automatically', async ({ page, stack, network }) => {
  test.setTimeout(120_000);
  const key = 'synthetic-autograb-indexer-secret';
  const queries: string[] = [];
  const server = createServer((request, response) => {
    const url = new URL(request.url ?? '/', 'http://127.0.0.1');
    if (url.searchParams.get('apikey') !== key) {
      response.writeHead(401).end();
      return;
    }
    const action = url.searchParams.get('t') ?? '';
    queries.push(action === 'search' && !url.searchParams.has('q') ? 'rss' : action);
    if (action === 'caps') {
      response.setHeader('Content-Type', 'application/xml');
      response.end('<caps><limits max="100"/><searching><movie-search available="yes" supportedParams="q,year"/></searching><categories><category id="2000" name="Movies"/></categories></caps>');
    } else if (action === 'search' && !url.searchParams.has('q')) {
      // Only the RSS feed carries the release; movie searches find nothing.
      response.setHeader('Content-Type', 'application/xml');
      response.end(`<rss><channel><item><guid>autograb-rss</guid><title>${title}</title>` +
        `<enclosure url="/api?t=get&amp;id=autograb-rss" length="${size}"/>` +
        `<attr name="category" value="2000"/><attr name="size" value="${size}"/></item></channel></rss>`);
    } else if (action === 'movie' || action === 'search') {
      response.setHeader('Content-Type', 'application/xml');
      response.end('<rss><channel></channel></rss>');
    } else if (action === 'get' && url.searchParams.get('id') === 'autograb-rss') {
      response.setHeader('Content-Type', 'application/x-nzb');
      response.end(nzb);
    } else {
      response.writeHead(400).end();
    }
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  try {
    await signIn(page, stack);

    // A delay profile holds Usenet releases for the movie slot.
    await page.getByRole('link', { name: 'Profiles', exact: true }).click();
    const delays = region(page, 'Delay profiles');
    await delays.getByRole('button', { name: 'New delay profile' }).click();
    const editor = region(page, 'New delay profile');
    await editor.getByLabel('Name', { exact: true }).fill('Short hold');
    await editor.getByLabel('Usenet delay (seconds)').fill(String(delaySeconds));
    await editor.getByLabel('Torrent delay (seconds)').fill('0');
    await expectAccessible(page, 'delay profile editor');
    await editor.getByRole('button', { name: 'Create delay profile' }).click();
    await expect(page.getByRole('status').filter({ hasText: 'Created “Short hold”.' })).toBeVisible();
    const profile = delays.locator('li.record').filter({ hasText: 'Short hold' });
    await expect(profile).toContainText(`${delaySeconds} s`);

    const slots = region(page, 'Slot delays');
    await slots.getByRole('combobox', { name: 'Delay for 1080p' }).selectOption({ label: 'Short hold' });
    await slots.getByRole('button', { name: 'Save slot delays' }).click();
    await expect(page.getByRole('status').filter({ hasText: 'Slot 1080p now delays with “Short hold”.' })).toBeVisible();
    await expect(profile).toContainText('Slot 1080p');
    await expectAccessible(page, 'delay profiles');

    // A Newznab indexer with RSS, then monitor the movie.
    await page.getByRole('link', { name: 'Indexers', exact: true }).click();
    const indexers = region(page, 'Indexers');
    await indexers.getByRole('button', { name: 'Add indexer' }).click();
    await indexers.getByLabel('Name', { exact: true }).fill('Synthetic RSS');
    await indexers.getByLabel('Protocol').selectOption('newznab');
    await indexers.getByLabel('Base URL').fill(`http://127.0.0.1:${(server.address() as AddressInfo).port}`);
    await indexers.getByLabel('API key').fill(key);
    await indexers.getByRole('checkbox', { name: 'RSS', exact: true }).check();
    await indexers.getByRole('button', { name: 'Save indexer' }).click();
    await expect(indexers.getByRole('listitem').filter({ hasText: 'Synthetic RSS' })).toBeVisible();
    await indexers.getByRole('listitem').filter({ hasText: 'Synthetic RSS' }).getByRole('button', { name: 'Test connection' }).click();
    await expect(indexers.getByText('Connection successful. Search modes: movie.')).toBeVisible();

    const movie = region(page, 'Lantern Harbor');
    await movie.getByRole('button', { name: 'Monitor Lantern Harbor' }).click();
    await expect(movie.getByText('Monitored', { exact: true })).toBeVisible();
    const grabs = region(page, 'Automatic grabs');
    await expect(grabs.getByText('No automatic grab decisions yet.')).toBeVisible();

    // The RSS poll brings the release; the slot delay holds it.
    await pollRSSNow(stack);
    await page.reload();
    await expect.poll(() => queries, { timeout: 45_000 }).toContain('rss');
    const held = grabs.getByRole('list', { name: 'Held releases' }).getByRole('listitem').filter({ hasText: title });
    await expect(held).toContainText('Delayed until');
    const decisions = grabs.getByRole('list', { name: 'Grab decisions' });
    const heldDecision = decisions.getByRole('listitem').filter({ hasText: 'Held' });
    await expect(heldDecision).toContainText(title);
    await expect(heldDecision).toContainText('RSS');
    await expect(heldDecision.getByLabel('Reason codes')).toContainText('Delay');
    expect(stack.nzbfast.adds).toHaveLength(0);
    await expectAccessible(page, 'dashboard with a held release');

    // When the delay ends the hold resolves and the release is grabbed once.
    const grabbed = decisions.getByRole('listitem').filter({ hasText: 'Grabbed' });
    await expect(grabbed).toContainText(title, { timeout: 45_000 });
    await expect(grabbed).toContainText('Hold came due');
    await expect(grabs.getByRole('list', { name: 'Held releases' })).toHaveCount(0);
    await expect.poll(() => stack.nzbfast.adds.length, { timeout: 30_000 }).toBe(1);
    const activity = region(page, 'Activity').locator('li.record').filter({ hasText: title });
    await expect(activity.getByText('Downloading', { exact: true })).toBeVisible();
    expect(queries.filter((query) => query === 'get')).toHaveLength(1);
    await expectAccessible(page, 'dashboard after the automatic grab');
    await expectNoSecrets(page, network, [...stack.forbidden, key]);
  } finally {
    await new Promise<void>((resolve, reject) => server.close((error) => error ? reject(error) : resolve()));
  }
});
