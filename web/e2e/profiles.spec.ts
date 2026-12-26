import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import { expect, expectAccessible, signIn, test } from './support/fixtures';
import { region } from './support/workflow';

const gib = 1024 ** 3;
// Synthetic releases; every title is invented for this test.
const titles = {
  webH264: 'Lantern.Harbor.2024.1080p.WEB-DL.H264-Alpha',
  bluray: 'Lantern.Harbor.2024.1080p.BluRay.x264-Beta',
  web720: 'Lantern.Harbor.2024.720p.WEB-DL.H264-Gamma',
  webX265: 'Lantern.Harbor.2024.1080p.WEB-DL.x265-Delta'
};
const sizes: Record<string, number> = {
  [titles.webH264]: 6 * gib,
  [titles.bluray]: 12 * gib,
  [titles.web720]: 3 * gib,
  [titles.webX265]: 4 * gib
};

function feed() {
  const items = Object.values(titles).map((title, index) => `<item><guid>profiles-${index}</guid><title>${title}</title>` +
    `<enclosure url="/api?t=get&amp;id=profiles-${index}" length="${sizes[title]}"/>` +
    `<attr name="category" value="2000"/><attr name="size" value="${sizes[title]}"/></item>`);
  return `<rss><channel>${items.join('')}</channel></rss>`;
}

test('score and rank releases with a quality profile linked to the movie slot', async ({ page, stack }) => {
  const key = 'synthetic-profiles-indexer-secret';
  const server = createServer((request, response) => {
    const url = new URL(request.url ?? '/', 'http://127.0.0.1');
    if (url.searchParams.get('apikey') !== key) {
      response.writeHead(401).end();
      return;
    }
    response.setHeader('Content-Type', 'application/xml');
    const action = url.searchParams.get('t');
    if (action === 'caps') {
      response.end('<caps><limits max="100"/><searching><movie-search available="yes" supportedParams="q,year"/></searching><categories><category id="2000" name="Movies"/></categories></caps>');
    } else if (action === 'movie') {
      response.end(feed());
    } else {
      response.writeHead(400).end();
    }
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  try {
    await signIn(page, stack);
    await page.getByRole('link', { name: 'Profiles', exact: true }).click();
    await expect(page.getByRole('heading', { level: 1, name: 'Profiles' })).toBeVisible();

    // The fresh server seeds a fixture profile linked to slot 1080p and an H.264 format.
    const profileList = region(page, 'Quality profiles');
    const formatList = region(page, 'Custom formats');
    const slots = region(page, 'Slot profiles');
    await expect(profileList.locator('li.record').filter({ hasText: 'Bonnyread fixture 1080p' })).toContainText('Slot 1080p');
    await expect(formatList.locator('li.record').filter({ hasText: 'H.264' })).toBeVisible();
    await expect(slots.getByRole('combobox', { name: 'Profile for 1080p' })).toHaveValue(/\d+/);
    // TV slots (PRF-084) list every TV slot definition; a slot without a link uses the built-in profile.
    const tvSlots = region(page, 'TV slot profiles');
    await expect(tvSlots).toBeVisible();
    await expectAccessible(page, 'profiles page');

    // A custom format that matches x265 encodes by release title.
    await formatList.getByRole('button', { name: 'New custom format' }).click();
    const formatForm = region(page, 'New custom format');
    await formatForm.getByLabel('Name', { exact: true }).fill('x265');
    const condition = formatForm.getByRole('group', { name: 'Condition 1' });
    await condition.getByLabel('Condition name').fill('x265 in title');
    await condition.getByLabel('Type').selectOption('release_title');
    await condition.getByLabel('Patterns').fill('\\bx265\\b');
    await expectAccessible(page, 'custom format editor');
    await formatForm.getByRole('button', { name: 'Create custom format' }).click();
    await expect(page.getByRole('status').filter({ hasText: 'Created “x265”.' })).toBeVisible();
    await expect(formatForm).toHaveCount(0);
    await expect(formatList.locator('li.record').filter({ hasText: 'x265 in title' })).toBeVisible();

    // A profile allowing WEB-DL and Blu-ray 1080p that sinks x265 below the minimum score.
    await profileList.getByRole('button', { name: 'New quality profile' }).click();
    const profileForm = region(page, 'New quality profile');
    await profileForm.getByLabel('Name', { exact: true }).fill('Lantern 1080p');
    await profileForm.getByRole('checkbox', { name: 'Allow WEBDL-1080p', exact: true }).check();
    await profileForm.getByRole('checkbox', { name: 'Allow Bluray-1080p', exact: true }).check();
    await profileForm.getByLabel('Cutoff').selectOption('Bluray-1080p');
    await profileForm.getByLabel('Minimum format score').fill('0');
    await profileForm.getByRole('spinbutton', { name: 'Score for x265', exact: true }).fill('-100');
    await expectAccessible(page, 'quality profile editor');
    await profileForm.getByRole('button', { name: 'Create quality profile' }).click();
    await expect(page.getByRole('status').filter({ hasText: 'Created “Lantern 1080p”.' })).toBeVisible();
    await expect(profileForm).toHaveCount(0);
    const created = profileList.locator('li.record').filter({ hasText: 'Lantern 1080p' });
    await expect(created).toContainText('Bluray-1080p, WEBDL-1080p');
    await expect(created).toContainText('x265 -100');

    await slots.getByRole('combobox', { name: 'Profile for 1080p' }).selectOption({ label: 'Lantern 1080p' });
    await slots.getByRole('button', { name: 'Save slot links' }).click();
    await expect(page.getByRole('status').filter({ hasText: 'Slot 1080p now uses “Lantern 1080p”.' })).toBeVisible();
    await expect(created).toContainText('Slot 1080p');

    // The linked profile cannot be deleted while a slot uses it.
    await created.getByRole('button', { name: 'Delete Lantern 1080p' }).click();
    await created.getByRole('button', { name: 'Confirm delete Lantern 1080p' }).click();
    await expect(created.getByRole('alert')).toBeVisible();
    await expect(created).toBeVisible();

    // Add the synthetic indexer, then monitor and search the movie.
    await page.getByRole('link', { name: 'Indexers', exact: true }).click();
    const indexers = region(page, 'Indexers');
    await indexers.getByRole('button', { name: 'Add indexer' }).click();
    await indexers.getByLabel('Name', { exact: true }).fill('Synthetic Profiles');
    await indexers.getByLabel('Protocol').selectOption('newznab');
    await indexers.getByLabel('Base URL').fill(`http://127.0.0.1:${(server.address() as AddressInfo).port}`);
    await indexers.getByLabel('API key').fill(key);
    await indexers.getByRole('button', { name: 'Save indexer' }).click();
    await expect(indexers.getByRole('listitem').filter({ hasText: 'Synthetic Profiles' })).toBeVisible();

    const movie = region(page, 'Lantern Harbor');
    await movie.getByRole('button', { name: 'Monitor Lantern Harbor' }).click();
    await expect(movie.getByText('Monitored', { exact: true })).toBeVisible();
    await movie.getByRole('button', { name: 'Search releases' }).click();

    const releases = region(page, 'Releases');
    const record = (title: string) => releases.locator('li.record').filter({ hasText: title });
    const reasons = (title: string) => record(title).locator('.reasons code').allTextContents();
    for (const title of Object.values(titles)) await expect(record(title)).toBeVisible();

    // The better quality wins and is listed first.
    const bluray = record(titles.bluray);
    await expect(bluray.getByText('Accepted', { exact: true })).toBeVisible();
    await expect(bluray.locator('.rank')).toHaveText('Rank #1');
    await expect(bluray).toContainText('Bluray-1080p');
    await expect(bluray).toContainText('Lantern 1080p');
    await expect(releases.locator('li.record').first()).toContainText(titles.bluray);

    // The WEB-DL H.264 release is accepted but ranks lower, losing on quality.
    const web = record(titles.webH264);
    await expect(web.getByText('Accepted', { exact: true })).toBeVisible();
    await expect(web.locator('.rank')).toHaveText(/^Rank #\d+$/);
    await expect(web.locator('.rank')).not.toHaveText('Rank #1');
    await expect(web.locator('.lost-to')).toHaveText('Lost to #1 on quality');
    await expect(web.getByRole('button', { name: 'Grab release' })).toBeEnabled();

    const sd = record(titles.web720);
    await expect(sd.getByText('Rejected', { exact: true })).toBeVisible();
    expect(await reasons(titles.web720)).toContain('QualityNotAllowed');
    await expect(sd.locator('.rank')).toHaveCount(0);
    await expect(sd.getByRole('button')).toHaveCount(0);

    const x265 = record(titles.webX265);
    await expect(x265.getByText('Rejected', { exact: true })).toBeVisible();
    expect(await reasons(titles.webX265)).toContain('CFBelowMinimum');
    await expect(x265).toContainText('x265 -100');
    await expect(x265.getByRole('button')).toHaveCount(0);

    await expectAccessible(page, 'release list with profile evaluations');
  } finally {
    await new Promise<void>((resolve, reject) => server.close((error) => error ? reject(error) : resolve()));
  }
});
