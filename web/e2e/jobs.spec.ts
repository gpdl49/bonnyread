import { expect, signIn, test } from './support/fixtures';
import type { components } from '../src/lib/schema';

type Job = components['schemas']['Job'];

test('the jobs page filters and requests cancellation', async ({ page, stack }) => {
  const now = '2026-12-30T00:00:00Z';
  let queued: Job = {
    id: '94001', type: 'housekeeping.run', state: 'queued', queueState: 'scheduled',
    createdAt: now, scheduledAt: now, startedAt: null, finishedAt: null, createdBy: '',
    target: { type: '', id: '' }, progress: {}, attempt: 0, maxAttempts: 1,
    canCancel: true, cancelEffect: 'Skip this run. Future runs keep their schedule.'
  };
  const running: Job = {
    ...queued, id: '94002', type: 'health.run', target: { type: 'health_check', id: 'storage' },
    state: 'running', queueState: 'running', startedAt: now, canCancel: false,
    cancelReason: 'This run has started and needs to finish its writes.'
  };
  await page.route('**/api/v1/jobs**', async (route) => {
    const url = new URL(route.request().url());
    if (url.pathname.endsWith('/94001/cancel')) {
      expect(route.request().method()).toBe('POST');
      expect(route.request().headers()['idempotency-key']).toBeTruthy();
      queued = { ...queued, state: 'cancelled', queueState: 'cancelled', canCancel: false, finishedAt: now };
      await route.fulfill({ json: queued });
    } else if (url.pathname.endsWith('/api/v1/jobs')) {
      const items = [running, queued].filter((job) => {
        const state = url.searchParams.get('state');
        const type = url.searchParams.get('type');
        return (!state || state === job.queueState) && (!type || type === job.type);
      });
      await route.fulfill({ json: { items, nextCursor: null } });
    } else {
      await route.continue();
    }
  });

  await signIn(page, stack);
  await page.getByRole('link', { name: 'Jobs', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Jobs', exact: true })).toBeVisible();
  const records = page.getByRole('region', { name: 'Job history' }).getByRole('listitem');
  await expect(records.getByText('Run health check', { exact: true })).toBeVisible();
  await expect(records.getByText('Housekeeping', { exact: true })).toBeVisible();
  await page.getByLabel('State', { exact: true }).selectOption('scheduled');
  await page.getByRole('button', { name: 'Apply filters' }).click();
  await expect(records.getByText('Run health check', { exact: true })).toHaveCount(0);
  await page.getByRole('button', { name: /Cancel job 94001/ }).click();
  await expect(page.getByRole('button', { name: 'Keep job' })).toBeFocused();
  await expect(page.getByText('Skip this run. Future runs keep their schedule.')).toBeVisible();
  await page.getByRole('button', { name: 'Confirm cancellation' }).click();
  await expect(page.getByText('Job cancelled.', { exact: true })).toBeVisible();
  await expect(page.getByText('No jobs match these filters.')).toBeVisible();
  await page.getByLabel('State', { exact: true }).selectOption('cancelled');
  await page.getByRole('button', { name: 'Apply filters' }).click();
  await expect(records.getByText('Cancelled', { exact: true })).toBeVisible();
});
