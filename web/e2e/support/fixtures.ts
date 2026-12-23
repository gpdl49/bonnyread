import AxeBuilder from '@axe-core/playwright';
import { test as base, expect, type Page, type Response } from '@playwright/test';
import { Stack } from './stack';

declare global {
  interface Window {
    __sse: { type: string; data: string }[];
    __pageInstance: string;
  }
}

/** Records every SSE frame the dashboard receives, so tests can prove updates arrived over the stream. */
const recordEvents = () => {
  const Native = window.EventSource;
  window.__sse = [];
  window.EventSource = class extends Native {
    constructor(url: string | URL, init?: EventSourceInit) {
      super(url, init);
      for (const type of ['resource.changed', 'job', 'search.indexer_completed', 'reset', 'message']) {
        super.addEventListener(type, (event) => window.__sse.push({ type, data: (event as MessageEvent).data }));
      }
    }
  };
};

type Captured = { url: string; headers: string; body: string };

export class Network {
  private readonly pending: Promise<Captured | undefined>[] = [];

  constructor(page: Page) {
    page.on('response', (response) => this.pending.push(capture(response)));
  }

  async all() {
    return (await Promise.all(this.pending)).filter((entry) => entry !== undefined);
  }
}

async function capture(response: Response): Promise<Captured | undefined> {
  const headers = JSON.stringify(await response.allHeaders().catch(() => ({})));
  // The SSE response never ends; its frames are checked through window.__sse.
  if ((response.headers()['content-type'] ?? '').startsWith('text/event-stream')) {
    return { url: response.url(), headers, body: '' };
  }
  const body = await response.text().catch(() => '');
  return { url: response.url(), headers, body };
}

export const test = base.extend<{ stack: Stack; network: Network; tvMonitoring: boolean; stagedRequests: boolean }>({
  tvMonitoring: [false, { option: true }],
  // Runs the stagedrequests build of the binary, with the draft request routes.
  stagedRequests: [false, { option: true }],
  stack: async ({ tvMonitoring, stagedRequests }, use, testInfo) => {
    const stack = await Stack.create({ tvMonitoring, stagedRequests });
    await use(stack);
    const failed = testInfo.status !== testInfo.expectedStatus;
    if (failed) await testInfo.attach('process-logs', { body: await stack.logs(), contentType: 'text/plain' });
    await stack.dispose({ keep: failed && Boolean(process.env.BONNYREAD_E2E_KEEP) });
  },
  page: async ({ page }, use) => {
    // The suite must reach only its own loopback servers; record and abort anything else.
    const external: string[] = [];
    await page.context().route((url) => url.hostname !== '127.0.0.1', (route) => {
      external.push(new URL(route.request().url()).origin);
      return route.abort('blockedbyclient');
    });
    await page.addInitScript(recordEvents);
    await use(page);
    expect(external, 'requests outside loopback').toEqual([]);
  },
  network: async ({ page }, use) => {
    await use(new Network(page));
  },
  baseURL: async ({ stack }, use) => {
    await use(stack.origin);
  }
});

export { expect };

export async function signIn(page: Page, stack: Stack) {
  await page.goto('/');
  await expect(page.getByRole('heading', { name: 'Owner sign-in' })).toBeVisible();
  await page.getByLabel('Username').fill(stack.username);
  await page.getByLabel('Password').fill(stack.secrets.owner);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
  await expect(page.getByRole('status').filter({ hasText: 'Live updates' })).toBeVisible();
}

/** Marks the current document so a later check can prove no navigation or reload happened. */
export async function markDocument(page: Page) {
  const marker = crypto.randomUUID();
  await page.evaluate((value) => { window.__pageInstance = value; }, marker);
  return async () => expect(await page.evaluate(() => window.__pageInstance)).toBe(marker);
}

export async function expectAccessible(page: Page, label: string) {
  const results = await new AxeBuilder({ page })
    .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa'])
    .analyze();
  const summary = results.violations.map((violation) => ({
    id: violation.id,
    impact: violation.impact,
    help: violation.help,
    targets: violation.nodes.map((node) => node.target.join(' '))
  }));
  expect(summary, `axe violations on ${label}`).toEqual([]);
}

/** Asserts no forbidden value appears in the DOM, browser storage, SSE frames or any HTTP response. */
export async function expectNoSecrets(page: Page, network: Network, forbidden: string[]) {
  const surfaces: Record<string, string> = {
    dom: await page.content(),
    inputs: JSON.stringify(await page.locator('input, textarea, select').evaluateAll((nodes) =>
      nodes.map((node) => (node as HTMLInputElement).value))),
    storage: await page.evaluate(() => JSON.stringify({ ...localStorage }) + JSON.stringify({ ...sessionStorage })),
    sse: JSON.stringify(await page.evaluate(() => window.__sse ?? []))
  };
  for (const [index, response] of (await network.all()).entries()) {
    surfaces[`response ${index} ${new URL(response.url).pathname}`] = response.headers + response.body;
  }
  const leaks = [];
  for (const [surface, text] of Object.entries(surfaces)) {
    for (const secret of forbidden) {
      if (text.includes(secret)) leaks.push(`${surface} contains a forbidden value (${secret.slice(0, 8)}…)`);
    }
  }
  expect(leaks).toEqual([]);
}
