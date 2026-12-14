import { createAPI, read, type Schema } from '$lib/api';

export class HealthPanel {
  issues = $state<Schema['HealthIssue'][]>([]);
  loading = $state(false);
  error = $state('');

  private readonly api;

  constructor(base: string) {
    this.api = createAPI(base);
  }

  async refresh() {
    this.loading = true;
    this.error = '';
    try {
      const payload = await read(this.api.GET('/api/v1/health'));
      this.issues = payload.issues;
    } catch (error) {
      this.error = error instanceof Error ? error.message : 'Could not load health issues.';
    } finally {
      this.loading = false;
    }
  }

  onEvent(event: { type?: string }) {
    if (event.type === 'health.failed' || event.type === 'health.restored') {
      void this.refresh();
    }
  }
}