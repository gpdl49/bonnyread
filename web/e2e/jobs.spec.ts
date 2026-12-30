import { DatabaseSync } from 'node:sqlite';
import { expect, signIn, test } from './support/fixtures';

test('the jobs page filters and cancels a scheduled River job', async ({ page, stack }) => {
  await signIn(page, stack);
  // A future job stays pending until the browser cancels it. Seed the test's
  // own database because the production API has no arbitrary job enqueue.
  const db = new DatabaseSync(stack.database);
  let id: string;
  try {
    db.exec('PRAGMA busy_timeout = 5000');
    const insert = db.prepare(`
      INSERT INTO river_job(kind, state, scheduled_at, finalized_at, metadata)
      VALUES (?, ?, ?, ?, jsonb(?))
    `);
    const now = new Date().toISOString();
    const later = new Date(Date.now() + 24 * 60 * 60 * 1000).toISOString();
    const attribution = '{"job_creator":"job-e2e-operator"}';
    insert.run('health.run', 'completed', now, now, attribution);
    id = String(insert.run('housekeeping.run', 'scheduled', later, null, attribution).lastInsertRowid);
  } finally {
    db.close();
  }

  await page.getByRole('link', { name: 'Jobs', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Jobs', exact: true })).toBeVisible();
  const records = page.getByRole('region', { name: 'Job history' }).getByRole('listitem');
  await page.getByLabel('Started by', { exact: true }).fill('job-e2e-operator');
  await page.getByRole('button', { name: 'Apply filters' }).click();
  await expect(records).toHaveCount(2);
  await expect(records.getByText('Run health check', { exact: true })).toBeVisible();
  await expect(records.getByText('Housekeeping', { exact: true })).toBeVisible();

  await page.getByLabel('State', { exact: true }).selectOption('scheduled');
  await page.getByRole('button', { name: 'Apply filters' }).click();
  await expect(records).toHaveCount(1);
  await expect(records.getByText('Run health check', { exact: true })).toHaveCount(0);
  await page.getByRole('button', { name: `Cancel job ${id}` }).click();
  await expect(page.getByRole('button', { name: 'Keep job' })).toBeFocused();
  await expect(page.getByText('Skip this run. Future runs keep their schedule.')).toBeVisible();
  await page.getByRole('button', { name: 'Confirm cancellation' }).click();
  await expect(page.getByText('Job cancelled.', { exact: true })).toBeVisible();
  await expect(page.getByText('No jobs match these filters.')).toBeVisible();

  await page.getByLabel('State', { exact: true }).selectOption('cancelled');
  await page.getByRole('button', { name: 'Apply filters' }).click();
  await expect(records.getByText('Cancelled', { exact: true })).toBeVisible();
  const response = await page.request.get(`${stack.origin}/api/v1/jobs/${id}`);
  expect(response.ok()).toBe(true);
  expect(await response.json()).toMatchObject({ id, state: 'cancelled', canCancel: false });
});
