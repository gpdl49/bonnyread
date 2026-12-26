import type { Schema } from '../src/lib/api';
import { FakeIssues, assertAdvertisedMatchesContract } from './support/fake-issues';
import { expect, expectAccessible, signIn, test } from './support/fixtures';
import { region } from './support/workflow';

test.beforeAll(assertAdvertisedMatchesContract);

test('report a problem, comment on it, resolve and reopen it', async ({ page, stack }) => {
  const fake = new FakeIssues();
  await fake.install(page);
  await signIn(page, stack);
  const owner: Schema['Principal'] = await (await page.request.get('/api/v1/auth/me')).json();
  fake.userId = owner.user.id;

  await page.getByRole('link', { name: 'Issues', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Issues', level: 1 })).toBeVisible();
  const listed = region(page, 'Reported problems');
  await expect(listed.getByText('No issues to show.')).toBeVisible();

  // An unknown title is refused and nothing is listed.
  const form = region(page, 'Report a problem');
  await form.getByLabel('Title ID').fill('999');
  await form.getByLabel('Kind of problem').selectOption('audio');
  await form.getByLabel('What is wrong?').fill('The audio drifts.');
  await form.getByRole('button', { name: 'Report problem' }).click();
  await expect(form.getByRole('alert')).toHaveText('The issue or title is not available to you.');
  await expect(listed.getByRole('listitem')).toHaveCount(0);

  await form.getByLabel('Title ID').fill('41');
  await form.getByLabel('Season ID (optional)').fill('410');
  await form.getByRole('button', { name: 'Report problem' }).click();
  await expect(form.getByText('Problem reported for Harbor Signal.')).toBeVisible();
  const row = listed.getByRole('listitem').filter({ hasText: 'Harbor Signal' });
  await expect(row).toContainText('Season 1 · Reported by owner · 0 comments');
  await expect(row.getByText('Audio', { exact: true })).toBeVisible();

  const id = fake.issues[0]!.id;
  await row.getByRole('button', { name: `View issue ${id} for Harbor Signal` }).click();
  const detail = region(page, `Issue ${id} · Harbor Signal`);
  await expect(detail.getByText('No comments yet.')).toBeVisible();
  await detail.getByLabel('Add a comment').fill('Still there after a rescan.');
  await detail.getByRole('button', { name: 'Add comment' }).click();
  await expect(detail.getByRole('list', { name: 'Comments' }).getByText('Still there after a rescan.')).toBeVisible();
  await expect(row).toContainText('1 comment');
  await expectAccessible(page, 'Issues');

  await detail.getByRole('button', { name: 'Resolve' }).click();
  await expect(detail.getByText('Issue resolved.')).toBeVisible();
  await expect(row.getByText('Resolved', { exact: true })).toBeVisible();
  await detail.getByRole('button', { name: 'Reopen' }).click();
  await expect(detail.getByText('Issue reopened.')).toBeVisible();

  // Someone else resolves it first: the conflict is shown with the current state.
  fake.resolveElsewhere(id);
  await detail.getByRole('button', { name: 'Resolve' }).click();
  await expect(detail.getByRole('alert')).toHaveText('The issue is already resolved.');
  await expect(detail.getByRole('button', { name: 'Reopen' })).toBeVisible();

  await listed.getByLabel('Status').selectOption('resolved');
  await expect(listed.getByRole('listitem')).toHaveCount(1);
  await listed.getByLabel('Status').selectOption('open');
  await expect(listed.getByText('No issues to show.')).toBeVisible();

  expect(fake.writes.every(({ key }) => Boolean(key))).toBe(true);
});

test('issues stay hidden without issue:read', async ({ page, stack }) => {
  await page.route('**/api/v1/auth/me', async (route) => {
    const response = await route.fetch();
    const principal: Schema['Principal'] = await response.json();
    await route.fulfill({ response, json: { ...principal, permissions: ['library:*'] } });
  });
  const fake = new FakeIssues();
  await fake.install(page);
  await signIn(page, stack);
  await expect(page.getByRole('link', { name: 'Issues', exact: true })).toHaveCount(0);
});
