import { expect, expectAccessible, expectNoSecrets, signIn, test } from './support/fixtures';
import { region } from './support/workflow';

test('Radarr and Sonarr previews show mapped, manual and unsupported fields with every secret withheld', async ({ page, stack, network }) => {
  await signIn(page, stack);
  const preview = region(page, 'Settings preview');
  await expect(preview.getByText('Load a Radarr or Sonarr preview')).toBeVisible();

  for (const [source, version] of [['Radarr', '6.4.4.10684'], ['Sonarr', '4.0.13.2931']] as const) {
    await preview.getByRole('group', { name: 'Settings source' }).getByRole('button', { name: source }).click();
    await expect(page.getByRole('status').filter({ hasText: `${source} settings preview loaded.` })).toBeVisible();
    await expect(preview.locator('.preview-meta')).toHaveText(new RegExp(`${source}\\s*v${version.replaceAll('.', '\\.')}`));
    const table = preview.getByRole('region', { name: 'Mapped settings fields' });
    const rows = table.locator('tbody tr');
    for (const status of ['Mapped', 'Manual', 'Unsupported']) {
      await expect(rows.filter({ has: page.getByText(status, { exact: true }) }).first(), `${source} ${status} row`).toBeVisible();
    }
    // Each row names its upstream provenance.
    for (const provenance of await rows.locator('td:first-child code').allTextContents()) {
      expect(provenance).toMatch(/^\/api\/v3\//);
    }
    // Connection credentials are referenced for re-entry, never copied.
    await expect(rows.filter({ hasText: 'Re-entry required' }).first()).toBeVisible();
    await expectAccessible(page, `${source} settings preview`);
  }

  // Both fake sources were read through the GET allowlist with their own keys only.
  expect(stack.radarr.requests).toContain('GET /api/v3/system/status');
  expect(stack.sonarr.requests).toContain('GET /api/v3/system/status');
  expect(stack.radarr.requests.every((entry) => entry.startsWith('GET /api/v3/'))).toBe(true);
  expect(stack.sonarr.requests.every((entry) => entry.startsWith('GET /api/v3/'))).toBe(true);
  await expectNoSecrets(page, network, stack.forbidden);
});
