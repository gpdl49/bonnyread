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
