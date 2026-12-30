import { expect, expectAccessible, expectNoSecrets, signIn, test } from './support/fixtures';
import { backends, editor, NamingBackend, openedNaming, openNaming, plexInput, schemeItem, schemeList } from './support/naming';
import { libraryFiles, monitorSearchAndGrab, region } from './support/workflow';

const status = (page: import('@playwright/test').Page, text: string | RegExp) =>
  page.getByRole('status').filter({ hasText: text });

for (const mode of backends) {
  test.describe(`naming (${mode})`, () => {
    test('create a scheme with live preview and per-field template issues', async ({ page, stack }) => {
      const backend = await NamingBackend.start(mode, page, stack);
      await openedNaming(page);
      await expectAccessible(page, 'naming page');

      await schemeList(page).getByRole('button', { name: 'New scheme' }).click();
      const form = editor(page);
      await expect(form.getByRole('heading', { name: 'New movie scheme' })).toBeVisible();
      await form.getByLabel('Name', { exact: true }).fill(plexInput.name);
      const preview = form.getByRole('region', { name: 'Preview' });
      await expect(preview.locator('.sample-path').first()).toBeVisible();

      // Typing is debounced: one burst of keystrokes sends far fewer previews than keys.
      const previews: string[] = [];
      page.on('request', (request) => {
        if (request.method() === 'POST' && request.url().endsWith('/api/v1/naming/preview')) previews.push(request.url());
      });
      const file = form.getByLabel('File template');
      await file.fill('');
      await file.pressSequentially('{Movie Ttle} ({Release Year})', { delay: 15 });
      const fileIssues = form.locator('#naming-file-issues');
      await expect(fileIssues).toContainText('unknown_token');
      await expect(file).toHaveAttribute('aria-invalid', 'true');
      expect(previews.length).toBeGreaterThan(0);
      expect(previews.length).toBeLessThan(6);
      await expectAccessible(page, 'scheme editor with template issues');

      // Saving anyway is rejected by the server with the same per-field issue.
      await form.getByRole('button', { name: 'Create scheme' }).click();
      await expect(form.getByRole('alert')).toContainText('Fix the issues shown for each field');
      await expect(fileIssues).toContainText('unknown_token');

      const folder = form.getByLabel('Movie folder template');
      await folder.fill('{Movie Title} {Quality Full}');
      await expect(form.locator('#naming-containerFolder-issues')).toContainText('file_token_in_container');
      await folder.fill(plexInput.templates.containerFolder);
      await file.fill(plexInput.templates.file);
      await form.getByLabel('Colons').selectOption('dash');
      await expect(fileIssues).toHaveCount(0);
      await expect(form.locator('#naming-containerFolder-issues')).toHaveCount(0);
      await expect(preview.getByText(/\d+ sample paths?\b/)).toBeVisible();
      if (backend.fake) {
        await expect(preview.getByText('Lantern Harbor (2024)/Lantern Harbor (2024) WEBDL-1080p.mkv', { exact: true })).toBeVisible();
      }
      await expectAccessible(page, 'scheme editor with a valid preview');

      await form.getByRole('button', { name: 'Create scheme' }).click();
      await expect(status(page, `Created “${plexInput.name}”.`)).toBeVisible();
      await expect(form).toHaveCount(0);
      const item = schemeItem(page, plexInput.name);
      await expect(item.getByText('Version 1')).toBeVisible();
      await expect(item.locator('dd code').nth(1)).toHaveText(plexInput.templates.file);
      // The built-in scheme stays read-only: it can be copied but not edited or deleted.
      const builtin = schemeList(page).locator('li.record').filter({ hasText: 'Built-in · read-only' });
      await expect(builtin.getByRole('button', { name: /^Edit/ })).toHaveCount(0);
      await expect(builtin.getByRole('button', { name: /^Delete/ })).toHaveCount(0);
      await expectAccessible(page, 'naming page after create');
    });

    test('a stale edit is rejected with 412 and reloads the latest version', async ({ page, stack, browser }) => {
      const backend = await NamingBackend.start(mode, page, stack);
      await backend.seed(page, plexInput);
      await openedNaming(page);
      await schemeList(page).getByRole('button', { name: `Edit ${plexInput.name}` }).click();
      const form = editor(page);
      await expect(form.getByLabel('Name', { exact: true })).toHaveValue(plexInput.name);

      const other = await backend.secondTab(browser);
      try {
        await openedNaming(other.page);
        await schemeList(other.page).getByRole('button', { name: `Edit ${plexInput.name}` }).click();
        const otherFile = editor(other.page).getByLabel('File template');
        await otherFile.fill('{Movie Title} ({Release Year}) - other tab');
        await editor(other.page).getByRole('button', { name: 'Save scheme' }).click();
        await expect(status(other.page, `Saved “${plexInput.name}”.`)).toBeVisible();

        if (mode === 'server') {
          // The naming SSE event refreshes the first tab without a reload and warns about the open edit.
          await expect(schemeItem(page, plexInput.name).getByText('Version 2')).toBeVisible();
          await expect(form.getByRole('status')).toContainText('changed in another tab or session');
        }

        await form.getByLabel('Name', { exact: true }).fill('Plex style renamed');
        const put = page.waitForRequest((request) => request.method() === 'PUT' && request.url().includes('/api/v1/naming/schemes/'));
        await form.getByRole('button', { name: 'Save scheme' }).click();
        expect((await put).headers()['if-match']).toBe('"1"');
        await expect(form.getByRole('alert')).toContainText('changed in another tab or session after you opened it');
        await expect(form.getByLabel('File template')).toHaveValue('{Movie Title} ({Release Year}) - other tab');
        await expect(form.getByLabel('Name', { exact: true })).toHaveValue(plexInput.name);
        await expect(form.getByText('Version 2')).toBeVisible();
        await expectAccessible(page, 'scheme editor after a 412 conflict');

        await form.getByLabel('Name', { exact: true }).fill('Plex style renamed');
        await form.getByRole('button', { name: 'Save scheme' }).click();
        await expect(status(page, 'Saved “Plex style renamed”.')).toBeVisible();
        if (mode === 'server') await expect(schemeItem(other.page, 'Plex style renamed')).toBeVisible();
      } finally {
        await other.close();
      }
    });

    test('assign the library root scheme; deleting it while assigned is refused with 409', async ({ page, stack }) => {
      const backend = await NamingBackend.start(mode, page, stack);
      await backend.seed(page, plexInput);
      await openedNaming(page);
      const root = region(page, 'Library root');
      await root.getByLabel('Naming scheme for the library root').selectOption({ label: plexInput.name });
      await root.getByRole('button', { name: 'Use scheme' }).click();
      await expect(status(page, `The library root now uses “${plexInput.name}”.`)).toBeVisible();
      await expect(root.locator('.effective-scheme')).toContainText(plexInput.name);
      const item = schemeItem(page, plexInput.name);
      await expect(item.getByText('Library root', { exact: true })).toBeVisible();

      await item.getByRole('button', { name: `Delete ${plexInput.name}` }).click();
      await item.getByRole('button', { name: `Confirm delete ${plexInput.name}` }).click();
      await expect(item.getByRole('alert')).toContainText('is assigned to the library root or a series, so it cannot be deleted');
      await expect(item).toBeVisible();
      await expectAccessible(page, 'delete refused while assigned');

      await root.getByRole('button', { name: 'Reset to built-in' }).click();
      await expect(status(page, 'The library root now uses the built-in scheme.')).toBeVisible();
      await item.getByRole('button', { name: `Delete ${plexInput.name}` }).click();
      await item.getByRole('button', { name: `Confirm delete ${plexInput.name}` }).click();
      await expect(status(page, `Deleted “${plexInput.name}”.`)).toBeVisible();
      await expect(schemeItem(page, plexInput.name)).toHaveCount(0);
    });

    test('the rename plan reflects the assigned scheme and applies renames', async ({ page, stack }) => {
      const backend = await NamingBackend.start(mode, page, stack);
      if (mode === 'server') {
        const { activity } = await monitorSearchAndGrab(page, stack);
        await stack.nzbfast.complete();
        await expect(activity.getByText('Imported', { exact: true })).toBeVisible({ timeout: 25_000 });
      }
      const before = mode === 'server' ? await libraryFiles(stack) : [];
      await backend.seed(page, plexInput);
      await openedNaming(page);
      const plan = region(page, 'Rename plan');
      await expect(plan.getByRole('note')).toContainText('nothing is moved until you apply');
      const entries = plan.getByRole('region', { name: 'Rename plan entries' });
      const imported = entries.locator('tr').filter({ hasText: 'Lantern Harbor (2024)/Lantern Harbor (2024).mp4' }).first();
      await expect(imported.getByText('Unchanged', { exact: true })).toBeVisible();
      await expectAccessible(page, 'rename plan with the built-in scheme');

      const root = region(page, 'Library root');
      await root.getByLabel('Naming scheme for the library root').selectOption({ label: plexInput.name });
      await root.getByRole('button', { name: 'Use scheme' }).click();
      await expect(plan.getByRole('status')).toContainText(`Using ${plexInput.name}`);
      await expect(imported.getByText('Would rename', { exact: true })).toBeVisible();
      await expect(imported.locator('td.path').nth(1)).toContainText('Lantern Harbor (2024)/Lantern Harbor (2024) ');
      if (backend.fake) {
        const adopted = entries.locator('tr').filter({ hasText: 'Harbor Light (2019)/Harbor Light.mkv' });
        await expect(adopted.getByText('Blocked', { exact: true })).toBeVisible();
        await expect(adopted.getByText('Adopted in place; read-only')).toBeVisible();
      }
      await plan.getByRole('button', { name: 'Refresh plan' }).click();
      await expect(imported.getByText('Would rename', { exact: true })).toBeVisible();
      await expectAccessible(page, 'rename plan with a custom scheme');
      // Viewing the plan never touches the library.
      if (mode === 'server') expect(await libraryFiles(stack)).toEqual(before);
      if (backend.fake) {
        const episode = entries.locator('tr').filter({ hasText: 'tvdb-101/Harbor.Signal.S01E02.mkv' });
        await expect(episode.getByText('TV', { exact: true })).toBeVisible();
        await expect(entries.locator('tr').filter({ hasText: 'Harbor.Signal.S01E03.mkv' }).getByText('File is missing on disk')).toBeVisible();
        await plan.getByRole('button', { name: 'Apply renames' }).click();
        await plan.getByRole('button', { name: 'Confirm apply' }).click();
        await expect(plan.getByRole('status', { name: 'Apply result' })).toContainText('Renamed 2 files · skipped 0');
        const lantern = entries.locator('tr').filter({ hasText: 'Lantern Harbor (2024)/' }).first();
        await expect(lantern.getByText('Unchanged', { exact: true })).toBeVisible();
        await expect(plan.getByRole('button', { name: 'Apply renames' })).toBeDisabled();
        await expectAccessible(page, 'rename plan after apply');
      }
    });

    test('create a scheme from Radarr with an explicit accept-defaults step and no secret exposed', async ({ page, stack, network }) => {
      const backend = await NamingBackend.start(mode, page, stack);
      await openedNaming(page);
      const radarr = region(page, 'Create from Radarr');
      await radarr.getByLabel('New scheme name').fill('Radarr naming');
      await radarr.getByRole('button', { name: 'Create from Radarr' }).click();

      const pending = radarr.getByRole('group', { name: 'Fields that need a decision' });
      await expect(pending).toContainText('No scheme was created');
      const review = pending.getByRole('region', { name: 'Radarr fields to review' });
      await expect(review.locator('tbody tr').filter({ hasText: 'Manual' }).first()).toBeVisible();
      await expect(schemeItem(page, 'Radarr naming')).toHaveCount(0);
      await expectAccessible(page, 'Radarr import awaiting a decision');

      await pending.getByRole('button', { name: 'Accept defaults and create' }).click();
      await expect(status(page, 'Created “Radarr naming” from the Radarr naming settings.')).toBeVisible();
      const outcomes = radarr.getByRole('region', { name: 'Radarr field outcomes' });
      await expect(outcomes.locator('tbody tr').filter({ hasText: 'Defaulted' }).first()).toBeVisible();
      await expect(schemeItem(page, 'Radarr naming').getByText('From Radarr', { exact: true })).toBeVisible();
      await expectAccessible(page, 'Radarr import created');

      // The hostile fixture's script payload is shown as text at most, never executed or injected.
      await expect(page.locator('script', { hasText: 'LEAK' })).toHaveCount(0);
      if (!backend.fake) expect(stack.radarr.requests.every((entry) => entry.startsWith('GET /api/v3/'))).toBe(true);
      await expectNoSecrets(page, network, stack.forbidden);
    });
  });
}

test('the naming page explains when the server has no naming support yet', async ({ page, stack }) => {
  await signIn(page, stack);
  const native = (await page.request.get(`${stack.origin}/api/v1/naming/schemes`)).status();
  test.info().annotations.push({ type: 'naming-backend', description: native === 501 ? 'server 501' : `stubbed 501 (server ${native})` });
  if (native !== 501) {
    await page.context().route(`${stack.origin}/api/v1/naming/**`, (route) => route.fulfill({
      status: 501, contentType: 'application/problem+json',
      body: JSON.stringify({ type: 'https://bonnyread.dev/problems/not_implemented', title: 'Not Implemented', status: 501,
        detail: 'Naming schemes are not implemented yet.', instance: 'stub', code: 'not_implemented' })
    }));
  }
  await openNaming(page);
  await expect(status(page, 'Naming is not available on this server yet.')).toBeVisible();
  await expect(page.getByRole('button', { name: 'New scheme' })).toHaveCount(0);
  await expectAccessible(page, 'naming unavailable');

  // The rest of the dashboard is unaffected, and the section stays in place
  // while the panels above it load.
  await page.route('**/api/v1/**', async (route) => {
    await new Promise((resolve) => setTimeout(resolve, 500));
    await route.fallback();
  });
  const lastPanel = page.waitForResponse((response) => response.url().includes('/api/v1/audit-events'));
  await page.getByRole('navigation', { name: 'Dashboard sections' }).getByRole('link', { name: 'Library files' }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'Movie operations' })).toBeVisible();
  await lastPanel;
  await page.waitForLoadState('networkidle');
  await expect.poll(async () => Math.round((await region(page, 'Library files').boundingBox())?.y ?? -1)).toBeLessThan(100);
  await expect(region(page, 'Library files')).toBeInViewport();
  await expect(page.getByText('Some data could not be refreshed.')).toHaveCount(0);
});
