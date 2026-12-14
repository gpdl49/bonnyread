import { expect, signIn, test } from './support/fixtures';

test('health panel lists active issues after sign-in', async ({ page, stack }) => {
  await signIn(page, stack);
  await expect(page.getByRole('heading', { name: 'Domain health', level: 2 })).toBeVisible();
  const health = page.waitForResponse((response) => response.url().endsWith('/api/v1/health') && response.ok());
  await page.getByRole('link', { name: 'Health' }).click();
  await health;
  await expect(page.getByText(/No active health issues|platform\./)).toBeVisible();
});