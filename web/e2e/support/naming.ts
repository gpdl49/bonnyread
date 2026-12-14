import type { Browser, Page } from '@playwright/test';
import type { components } from '../../src/lib/schema';
import { expect, signIn, test } from './fixtures';
import { FakeNamingAPI } from './naming-fake';
import type { Stack } from './stack';
import { region } from './workflow';

type SchemeInput = components['schemas']['NamingSchemeInput'];

/**
 * `server` runs against the real Go naming handlers and is marked fixme while
 * the server still answers 501. `contract fake` routes the naming API to an
 * in-browser fake so the UI flows are covered before the backend lands.
 */
export type Backend = 'server' | 'contract fake';
export const backends: Backend[] = ['server', 'contract fake'];

export const plexInput: SchemeInput = {
  name: 'Plex style',
  templates: { containerFolder: '{Movie Title} ({Release Year})', file: '{Movie Title} ({Release Year}) {Quality Full}' },
  options: { rename: true, colonMode: 'dash', illegalMode: 'replace' }
};

export class NamingBackend {
  private constructor(readonly mode: Backend, readonly stack: Stack, readonly fake?: FakeNamingAPI) {}

  /** Signs in and selects the backend; a `server` run without the naming handlers becomes fixme. */
  static async start(mode: Backend, page: Page, stack: Stack) {
    const fake = mode === 'contract fake' ? new FakeNamingAPI(stack.radarr.origin) : undefined;
    const backend = new NamingBackend(mode, stack, fake);
    await backend.attach(page);
    await signIn(page, stack);
    if (mode === 'server') {
      const status = (await page.request.get(`${stack.origin}/api/v1/naming/schemes`)).status();
      test.info().annotations.push({ type: 'naming-backend', description: `server GET /naming/schemes -> ${status}` });
      test.fixme(status !== 200, `The naming backend is not on this build yet (GET /api/v1/naming/schemes returned ${status}).`);
    } else {
      test.info().annotations.push({ type: 'naming-backend', description: 'contract fake (in-browser route)' });
    }
    return backend;
  }

  async attach(page: Page) {
    await this.fake?.install(page.context(), this.stack.origin);
  }

  /** Creates a scheme directly through the API (or the fake) to set up a test. */
  async seed(page: Page, input: SchemeInput) {
    if (this.fake) return this.fake.add(input);
    const response = await page.request.post(`${this.stack.origin}/api/v1/naming/schemes`, {
      data: input, headers: { Origin: this.stack.origin }
    });
    expect(response.status(), await response.text()).toBe(201);
    return response.json();
  }

  /** A second signed-in browser context on the same deployment, as another tab or device would be. */
  async secondTab(browser: Browser) {
    const context = await browser.newContext({ baseURL: this.stack.origin });
    await context.route((url) => url.hostname !== '127.0.0.1', (route) => route.abort('blockedbyclient'));
    const page = await context.newPage();
    await this.attach(page);
    await signIn(page, this.stack);
    return { page, close: () => context.close() };
  }
}

export async function openNaming(page: Page) {
  await page.getByRole('navigation', { name: 'Dashboard sections' }).getByRole('link', { name: 'Naming' }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'Naming schemes' })).toBeVisible();
  await expect(page).toHaveURL(/#naming$/);
}

export async function openedNaming(page: Page) {
  await openNaming(page);
  await expect(schemeList(page).getByText('Built-in · read-only', { exact: true })).toBeVisible();
}

export const schemeList = (page: Page) => region(page, 'Schemes');
export const schemeItem = (page: Page, name: string) =>
  schemeList(page).locator('li.record').filter({ has: page.locator('.record-top strong', { hasText: new RegExp(`^${name}$`) }) });
export const editor = (page: Page) => page.locator('#naming-editor');
