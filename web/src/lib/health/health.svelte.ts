import { APIError, createAPI, describe, read, type Schema } from '$lib/api';

export const healthEventTypes = ['health.failed', 'health.restored'];

/** Lists active health issues and refetches when a health event or reset arrives. */
export class HealthPanel {
  issues = $state<Schema['HealthIssue'][]>([]);
  loaded = $state(false);
  error = $state('');

  private readonly api;
  private sequence = 0;

  constructor(base: string, private readonly signInRequired: () => void = () => {}) {
    this.api = createAPI(base);
  }

  async refresh() {
    const current = ++this.sequence;
    try {
      const payload = await read(this.api.GET('/api/v1/health'));
      if (current !== this.sequence) return;
      this.issues = payload.issues;
      this.error = '';
    } catch (error) {
      if (current !== this.sequence) return;
      if (error instanceof APIError && error.status === 401) {
        this.signInRequired();
        return;
      }
      this.error = describe(error);
    } finally {
      if (current === this.sequence) this.loaded = true;
    }
  }

  /** Health events carry ids and codes only, so the list is refetched. */
  handleEvent() {
    void this.refresh();
  }
}
