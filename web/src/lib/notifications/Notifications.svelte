<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { APIError, createAPI, describe, read, readPages, request, type Schema } from '$lib/api';
  import { can } from '$lib/security/permissions';

  let { principal }: { principal: Schema['Principal'] | undefined } = $props();
  const api = createAPI(base);
  const scriptOwner = $derived(principal?.assignments?.some((assignment) =>
    assignment.role === 'owner' && assignment.adult && assignment.kinds.length === 0 &&
    assignment.libraryGroupIds.length === 0 && assignment.ownership === null
  ) ?? false);
  const labels: Record<Schema['NotificationDriver'], string> = {
    webhook: 'Webhook', email: 'Email', discord: 'Discord', slack: 'Slack', telegram: 'Telegram', ntfy: 'ntfy',
    gotify: 'Gotify', pushover: 'Pushover', apprise: 'Apprise API', kavita: 'Kavita library scan',
    plex: 'Plex library refresh', jellyfin: 'Jellyfin library refresh', emby: 'Emby library refresh', kodi: 'Kodi library refresh',
    script: 'Custom script', alertmanager: 'Alertmanager'
  };
  type MessageDriver = 'discord' | 'slack' | 'telegram' | 'ntfy' | 'gotify' | 'pushover' | 'apprise' | 'kavita' |
    'plex' | 'jellyfin' | 'emby' | 'kodi';
  // Media-server refresh drivers (IMP-078): no message, path mappings instead.
  const refreshDrivers = ['plex', 'jellyfin', 'emby', 'kodi'];
  const refreshNote = 'Subscribe to file events. Ten seconds after a change, the server rescans the changed paths; in-place imports send nothing.';
  type MessageField = { label: string; placeholder: string; required: boolean };
  // Per-driver message settings (PLT-079). The token and recipient are write-only.
  const messageForms: Record<MessageDriver, {
    url: MessageField; token?: MessageField; recipient?: MessageField; priority?: [number, number]; tags?: string; note?: string;
    paths?: boolean;
  }> = {
    discord: { url: { label: 'Discord webhook URL', placeholder: 'https://discord.com/api/webhooks/…', required: true } },
    slack: { url: { label: 'Slack incoming webhook URL', placeholder: 'https://hooks.slack.com/services/…', required: true } },
    telegram: {
      url: { label: 'Bot API URL', placeholder: 'https://api.telegram.org', required: false },
      token: { label: 'Bot token', placeholder: '123456:ABC…', required: true },
      recipient: { label: 'Chat ID or @channel', placeholder: '-1001234567890', required: true }
    },
    ntfy: {
      url: { label: 'ntfy server URL', placeholder: 'https://ntfy.sh', required: true },
      token: { label: 'Access token', placeholder: 'Optional', required: false },
      recipient: { label: 'Topic', placeholder: 'bonnyread-alerts', required: true },
      priority: [1, 5], tags: 'Tags or emoji short codes, comma-separated'
    },
    gotify: {
      url: { label: 'Gotify server URL', placeholder: 'https://gotify.example', required: true },
      token: { label: 'Application token', placeholder: 'A…', required: true }, priority: [0, 10]
    },
    pushover: {
      url: { label: 'Pushover API URL', placeholder: 'https://api.pushover.net', required: false },
      token: { label: 'Application token', placeholder: '30 characters', required: true },
      recipient: { label: 'User or group key', placeholder: '30 characters', required: true }, priority: [-2, 1]
    },
    apprise: {
      url: { label: 'Apprise API notify URL', placeholder: 'http://apprise:8000/notify/apprise', required: true },
      tags: 'Apprise tags, comma-separated (any of them)'
    },
    kavita: {
      url: { label: 'Kavita server URL', placeholder: 'https://kavita.example', required: true },
      token: { label: 'Kavita API key', placeholder: 'From the Kavita user settings', required: true },
      note: 'Each subscribed event asks Kavita to scan all libraries.'
    },
    plex: {
      url: { label: 'Plex server URL', placeholder: 'http://plex:32400', required: true },
      token: { label: 'Plex token', placeholder: 'X-Plex-Token', required: true }, note: refreshNote, paths: true
    },
    jellyfin: {
      url: { label: 'Jellyfin server URL', placeholder: 'http://jellyfin:8096', required: true },
      token: { label: 'Jellyfin API key', placeholder: 'From the dashboard API keys', required: true }, note: refreshNote, paths: true
    },
    emby: {
      url: { label: 'Emby server URL', placeholder: 'http://emby:8096', required: true },
      token: { label: 'Emby API key', placeholder: 'From the dashboard API keys', required: true }, note: refreshNote, paths: true
    },
    kodi: {
      url: { label: 'Kodi web server URL', placeholder: 'http://kodi:8080', required: true },
      token: { label: 'Kodi user:password', placeholder: 'Optional', required: false }, note: refreshNote, paths: true
    }
  };
  const messageForm = (value: Schema['NotificationDriver']) =>
    value in messageForms ? messageForms[value as MessageDriver] : undefined;
  const templated = (value: Schema['NotificationDriver']) =>
    value === 'email' || (value in messageForms && value !== 'kavita' && !refreshDrivers.includes(value));
  const securityLabels = { starttls: 'STARTTLS', implicit_tls: 'Implicit TLS', none: 'Plaintext (localhost only)' };
  const defaultPorts = { starttls: 587, implicit_tls: 465, none: 25 };
  const severities = ['info', 'warning', 'error'] as const;
  const failureLabels: Record<string, string> = {
    receiver_rejected: 'The receiver rejected the delivery.',
    receiver_unreachable: 'The receiver could not be reached.',
    receiver_gone: 'The receiver returned HTTP 410. Update the URL and re-enable the connection.',
    target_unavailable: 'The connection or its subscription is unavailable.',
    delivery_expired: 'The delivery expired during retry.',
    scripts_disabled: 'Scripts are disabled on this server.',
    script_unavailable: 'The script executable is unavailable.',
    script_failed: 'The script exited unsuccessfully.',
    script_timed_out: 'The script exceeded its time limit.',
    target_url_invalid: 'The receiver URL is invalid.',
    smtp_unreachable: 'The SMTP server could not be reached.',
    smtp_tls_failed: 'The TLS connection to the SMTP server failed.',
    smtp_starttls_unavailable: 'The SMTP server does not offer STARTTLS.',
    smtp_plaintext_refused: 'Plaintext SMTP is allowed only to localhost.',
    smtp_auth_unsupported: 'The SMTP server offers no supported sign-in method.',
    smtp_auth_failed: 'The SMTP server rejected the username or password.',
    smtp_temporary_failure: 'The SMTP server asked to try again later.',
    smtp_rejected: 'The SMTP server rejected the message.',
    template_render_failed: 'A message template could not be rendered.',
    email_settings_invalid: 'The email settings are invalid.',
    message_settings_invalid: 'The connection settings are invalid.'
  };
  const path = '/api/v1/notification-targets/{targetId}' as const;
  const deliveriesPath = '/api/v1/notification-targets/{targetId}/deliveries' as const;

  type Filter = NonNullable<Schema['NotificationSubscription']['filter']>;
  type SubscriptionDraft = {
    key: string; pattern: string; kinds: string; tags: string; slots: string; severity: string; ownOnly: boolean;
  };
  type TemplateDraft = {
    key: string; eventType: string; subject: string; text: string; html: string;
    preview?: Schema['NotificationTemplatePreview']; errors: string[];
  };

  let targets = $state<Schema['NotificationTarget'][]>([]);
  let catalog = $state<Schema['NotificationEventType'][]>([]);
  let deliveries = $state<Schema['NotificationDelivery'][]>([]);
  let selected = $state<Schema['NotificationTarget']>();
  let history = $state<Schema['NotificationTarget']>();
  let confirmation = $state<Schema['NotificationTarget']>();
  let editing = $state(false);
  let loaded = $state(false);
  let busy = $state(false);
  let error = $state('');
  let notice = $state('');
  let name = $state('');
  let driver = $state<Schema['NotificationDriver']>('webhook');
  let enabled = $state(true);
  let personal = $state(false);
  let urls = $state('');
  let signing = $state<'keep' | 'generated' | 'shared' | 'off'>('generated');
  let secret = $state('');
  let scriptPath = $state('');
  let argumentsText = $state('');
  let clearArguments = $state(false);
  let timeout = $state(60);
  let severity = $state<Schema['NotificationSeverity']>('warning');
  let subscriptions = $state<SubscriptionDraft[]>([]);
  let templateCatalog = $state<Schema['NotificationTemplateDefault'][]>([]);
  let templates = $state<TemplateDraft[]>([]);
  let emailHost = $state('');
  let emailPort = $state<number | undefined>();
  let emailSecurity = $state<Schema['NotificationEmailSecurity']>('starttls');
  let emailUsername = $state('');
  let emailPassword = $state('');
  let clearUsername = $state(false);
  let clearPassword = $state(false);
  let emailFrom = $state('');
  let emailTo = $state('');
  let emailReplyTo = $state('');
  let accessToken = $state('');
  let recipient = $state('');
  let clearAccessToken = $state(false);
  let priority = $state('');
  let tags = $state('');
  // Path mappings, one "from => to" per line.
  let pathMappings = $state('');
  const showEditor = $derived(editing && (driver !== 'script' || scriptOwner));

  onMount(() => {
    void run(async () => {
      const [events, defaults] = await Promise.all([
        read(api.GET('/api/v1/notification-event-types')), read(api.GET('/api/v1/notification-templates')), refresh()
      ]);
      catalog = events.items;
      templateCatalog = defaults.items;
    });
  });

  async function refresh() {
    targets = await readPages((cursor) => read(api.GET('/api/v1/notification-targets', { params: { query: { cursor } } })));
    loaded = true;
  }

  async function run(work: () => Promise<void>) {
    if (busy) return;
    busy = true;
    notice = '';
    error = '';
    try { await work(); }
    catch (cause) { error = describe(cause); }
    finally { busy = false; }
  }

  function subscription(value?: Schema['NotificationSubscription']): SubscriptionDraft {
    return {
      key: crypto.randomUUID(), pattern: value?.eventPattern ?? '',
      kinds: value?.filter?.mediaKinds?.join(', ') ?? '',
      tags: value?.filter?.tags?.join(', ') ?? '', slots: value?.filter?.slots?.join(', ') ?? '',
      severity: value?.filter?.minSeverity ?? '', ownOnly: value?.filter?.ownOnly ?? false
    };
  }

  function open(target?: Schema['NotificationTarget']) {
    selected = target;
    name = target?.name ?? '';
    driver = target?.driver ?? 'webhook';
    enabled = target?.enabled ?? true;
    personal = Boolean(target?.ownerUserId);
    urls = '';
    signing = target ? 'keep' : 'generated';
    secret = '';
    scriptPath = target?.scriptPath ?? '';
    argumentsText = '';
    clearArguments = false;
    timeout = target?.scriptTimeoutSeconds ?? 60;
    severity = target?.minimumSeverity ?? 'warning';
    subscriptions = target?.subscriptions.map(subscription) ?? [];
    emailHost = target?.email?.host ?? '';
    emailPort = target?.email?.port;
    emailSecurity = target?.email?.security ?? 'starttls';
    emailUsername = '';
    emailPassword = '';
    clearUsername = false;
    clearPassword = false;
    emailFrom = target?.email?.from ?? '';
    emailTo = target?.email?.to.join('\n') ?? '';
    emailReplyTo = target?.email?.replyTo ?? '';
    templates = target?.templates?.map((value) => templateDraft(value)) ?? [];
    accessToken = '';
    recipient = '';
    clearAccessToken = false;
    priority = target?.message?.priority === undefined ? '' : String(target.message.priority);
    tags = target?.message?.tags.join(', ') ?? '';
    pathMappings = target?.message?.pathMappings?.map((m) => `${m.from} => ${m.to}`).join('\n') ?? '';
    editing = true;
  }

  function templateDraft(value?: Schema['NotificationTemplate']): TemplateDraft {
    const used = new Set(templates.map((draft) => draft.eventType));
    const fallback = templateCatalog.find((item) => !used.has(item.eventType))?.template;
    const source = value ?? fallback;
    return {
      key: crypto.randomUUID(), eventType: source?.eventType ?? '', subject: source?.subject ?? '',
      text: source?.text ?? '', html: source?.html ?? '', errors: []
    };
  }

  function loadDefault(draft: TemplateDraft) {
    const item = templateCatalog.find((entry) => entry.eventType === draft.eventType);
    if (!item) return;
    draft.subject = item.template.subject;
    draft.text = item.template.text;
    draft.html = item.template.html ?? '';
    draft.preview = undefined;
    draft.errors = [];
  }

  function templateBody(draft: TemplateDraft): Schema['NotificationTemplate'] {
    return { eventType: draft.eventType, subject: draft.subject, text: draft.text, ...(draft.html.trim() ? { html: draft.html } : {}) };
  }

  function templateErrors(cause: unknown) {
    return cause instanceof APIError && cause.problem?.code === 'template_invalid'
      ? (cause.problem.errors ?? []).map((item) => item.message)
      : [describe(cause)];
  }

  async function previewTemplate(draft: TemplateDraft) {
    draft.errors = [];
    draft.preview = undefined;
    try {
      draft.preview = await read(api.POST('/api/v1/notification-templates/preview', { body: templateBody(draft) }));
    } catch (cause) {
      draft.errors = templateErrors(cause);
    }
  }

  function closeEditor() {
    secret = '';
    emailPassword = '';
    emailUsername = '';
    accessToken = '';
    recipient = '';
    urls = '';
    argumentsText = '';
    editing = false;
  }

  function split(value: string, separator = ',') {
    return [...new Set(value.split(separator).map((part) => part.trim()).filter(Boolean))];
  }

  function settings(): Schema['NotificationTargetUpdate'] {
    const body: Schema['NotificationTargetUpdate'] = { name, enabled };
    if (driver !== 'script' && urls.trim()) body.urls = split(urls, '\n');
    if (driver === 'webhook') {
      if (signing === 'shared') body.signingSecret = secret;
      if (signing === 'off') body.signingSecret = null;
    } else if (driver === 'email') {
      const email: Schema['NotificationEmailSettings'] = {
        host: emailHost.trim(), security: emailSecurity, from: emailFrom.trim(), to: split(emailTo.replaceAll(',', '\n'), '\n')
      };
      if (emailPort) email.port = emailPort;
      if (emailReplyTo.trim()) email.replyTo = emailReplyTo.trim();
      if (clearUsername) email.username = null;
      else if (emailUsername) email.username = emailUsername;
      if (clearPassword) email.password = null;
      else if (emailPassword) email.password = emailPassword;
      body.email = email;
      body.templates = templates.map(templateBody);
    } else if (messageForm(driver)) {
      const message: Schema['NotificationMessageSettings'] = {};
      if (clearAccessToken) message.accessToken = null;
      else if (accessToken) message.accessToken = accessToken;
      if (recipient.trim()) message.recipient = recipient.trim();
      if (messageForm(driver)?.priority) message.priority = priority === '' ? null : Number(priority);
      if (messageForm(driver)?.tags) message.tags = split(tags);
      if (messageForm(driver)?.paths) {
        message.pathMappings = pathMappings.split('\n').map((line) => line.trim()).filter(Boolean).map((line) => {
          const [from, to] = line.split('=>').map((part) => part.trim());
          if (!from || !to) throw new Error('Enter each path mapping as "from => to".');
          return { from, to };
        });
      }
      body.message = message;
      if (templated(driver)) body.templates = templates.map(templateBody);
    } else if (driver === 'script') {
      body.scriptPath = scriptPath;
      body.scriptTimeoutSeconds = timeout;
      if (argumentsText || clearArguments) body.scriptArguments = clearArguments ? [] : argumentsText.split('\n');
    } else {
      body.minimumSeverity = severity;
    }
    if (driver !== 'alertmanager') {
      body.subscriptions = subscriptions.map((sub) => {
        const filter: Filter = {};
        if (sub.kinds) filter.mediaKinds = split(sub.kinds) as NonNullable<Filter['mediaKinds']>;
        if (sub.slots) filter.slots = split(sub.slots);
        if (sub.tags) filter.tags = split(sub.tags);
        if (sub.severity) filter.minSeverity = sub.severity as Filter['minSeverity'];
        if (sub.ownOnly) filter.ownOnly = true;
        return { eventPattern: sub.pattern.trim(), filter };
      });
    }
    return body;
  }

  async function save() {
    const body = settings();
    for (const draft of templates) draft.errors = [];
    try {
      await persist(body);
    } catch (cause) {
      if (cause instanceof APIError && cause.problem?.code === 'template_invalid') {
        for (const item of cause.problem.errors ?? []) {
          const index = Number(/^\/templates\/(\d+)\//.exec(item.pointer)?.[1]);
          const draft = templates[index];
          if (draft) draft.errors = [...draft.errors, item.message];
        }
      }
      throw cause;
    }
    closeEditor();
    await refresh();
    notice = 'Notification connection saved.';
  }

  async function persist(body: Schema['NotificationTargetUpdate']) {
    if (selected) {
      await read(api.PATCH(path, {
        body, headers: { 'Content-Type': 'application/merge-patch+json' },
        params: { path: { targetId: selected.id }, header: { 'If-Match': `"${selected.version}"` } }
      }));
    } else {
      await read(api.POST('/api/v1/notification-targets', {
        params: { header: { 'Idempotency-Key': crypto.randomUUID() } },
        body: { ...body, name, driver, ...(personal && driver !== 'alertmanager' ? { ownerUserId: principal?.user.id } : {}) }
      }));
    }
  }

  async function remove(target: Schema['NotificationTarget']) {
    await request(api.DELETE(path, {
      params: { path: { targetId: target.id }, header: { 'If-Match': `"${target.version}"` } }
    }));
    confirmation = undefined;
    if (history?.id === target.id) history = undefined;
    await refresh();
    notice = 'Notification connection deleted.';
  }

  async function showHistory(target: Schema['NotificationTarget']) {
    deliveries = await readPages((cursor) => read(api.GET(deliveriesPath, {
      params: { path: { targetId: target.id }, query: { cursor } }
    })));
    history = target;
  }

  async function sendTest(target: Schema['NotificationTarget']) {
    const result = await read(api.POST('/api/v1/notification-targets/{targetId}/test', {
      params: { path: { targetId: target.id }, header: { 'Idempotency-Key': crypto.randomUUID() } }
    }));
    await showHistory(target);
    await refresh();
    if (result.status === 'sent') notice = 'Test notification sent.';
    else error = result.error ? failureLabels[result.error] ?? 'Test notification failed.' : 'Test notification failed.';
  }
</script>

{#snippet templateEditor()}
        <fieldset>
          <legend>Message templates</legend>
          <small>Templates use Mustache, for example <code>{'{{data.releaseTitle}}'}</code>. Events without a template here use the default.</small>
          {#each templates as draft, index (draft.key)}
            {@const variables = templateCatalog.find((item) => item.eventType === draft.eventType)?.variables ?? []}
            <div class="subscription">
              <label>Template event
                <select bind:value={draft.eventType} onchange={() => loadDefault(draft)}>
                  {#each templateCatalog as item (item.eventType)}<option value={item.eventType}>{item.eventType}</option>{/each}
                </select>
              </label>
              <label>Subject template <input bind:value={draft.subject} required maxlength="1024" /></label>
              <label>Plain-text template <textarea bind:value={draft.text} rows="5" required></textarea></label>
              <label>HTML template <textarea bind:value={draft.html} rows="5" placeholder="Optional. Values are HTML-escaped."></textarea></label>
              <details>
                <summary>Template variables</summary>
                <ul class="variables">
                  {#each variables as variable (variable.name)}
                    <li><code>{variable.name}</code> <span class="subtle">{variable.type}</span> {variable.description}</li>
                  {/each}
                </ul>
              </details>
              {#each draft.errors as message (message)}<p class="alert">{message}</p>{/each}
              <div class="actions">
                <button type="button" class="button secondary" onclick={() => void previewTemplate(draft)}>Preview template</button>
                <button type="button" class="button secondary" onclick={() => loadDefault(draft)}>Reset to default</button>
                <button type="button" class="button secondary" onclick={() => templates.splice(index, 1)}>Remove template</button>
              </div>
              {#if draft.preview}
                <div class="preview" aria-label="Template preview" role="group">
                  <p><strong>Subject:</strong> {draft.preview.subject}</p>
                  <pre>{draft.preview.text}</pre>
                  {#if draft.preview.html}
                    <iframe title="HTML preview" sandbox="" srcdoc={draft.preview.html}></iframe>
                  {/if}
                </div>
              {/if}
            </div>
          {/each}
          <button type="button" class="button secondary" onclick={() => templates.push(templateDraft())}
            disabled={templates.length >= Math.min(20, templateCatalog.length)}>Add template</button>
        </fieldset>
{/snippet}

<section id="notifications" class="panel" aria-labelledby="notifications-title" aria-busy={busy}>
  <header class="panel-head">
    <h2 id="notifications-title">Notifications</h2>
    {#if can(principal, 'notification:create') && !showEditor}
      <button type="button" class="button secondary" onclick={() => open()} disabled={busy}>Add notification</button>
    {/if}
  </header>

  {#if error}<p role="alert" class="alert">{error}</p>{/if}
  {#if notice}<p role="status">{notice}</p>{/if}

  {#if showEditor}
    <form class="notification-form" onsubmit={(event) => { event.preventDefault(); void run(save); }}>
      <div class="fields">
        <label>Name <input bind:value={name} required maxlength="100" /></label>
        <label>Connection type
          <select bind:value={driver} disabled={Boolean(selected)}>
            {#each Object.entries(labels) as [value, label] (value)}
              {#if value !== 'script' || scriptOwner}<option {value}>{label}</option>{/if}
            {/each}
          </select>
        </label>
      </div>

      {#if driver === 'webhook'}
        <label>Webhook URL
          <input type="url" bind:value={urls} placeholder={selected?.urlsSet ? 'Leave blank to keep the saved URL' : 'https://receiver.example/events'}
            required={!selected?.urlsSet} autocomplete="off" />
        </label>
        <label>Webhook signing
          <select bind:value={signing}>
            {#if selected}<option value="keep">Keep current setting</option>{:else}
              <option value="generated">Generate a signing secret</option>
            {/if}
            <option value="shared">Use a shared secret</option>
            <option value="off">Disable signing</option>
          </select>
        </label>
        {#if signing === 'shared'}
          <label>Signing secret <input type="password" bind:value={secret} minlength="32" maxlength="1024" required autocomplete="new-password" /></label>
        {/if}
        {#if signing === 'generated'}
          <small>To verify signatures on the receiver, enter the same shared secret in both systems.</small>
        {/if}
      {:else if driver === 'email'}
        <div class="fields">
          <label>SMTP host <input bind:value={emailHost} required maxlength="253" placeholder="smtp.example.com" autocomplete="off" /></label>
          <label>Connection security
            <select bind:value={emailSecurity}>
              {#each Object.entries(securityLabels) as [value, label] (value)}<option {value}>{label}</option>{/each}
            </select>
          </label>
          <label>SMTP port <input type="number" bind:value={emailPort} min="1" max="65535" placeholder={String(defaultPorts[emailSecurity])} /></label>
        </div>
        {#if emailSecurity === 'none'}
          <small>Plaintext is accepted only for localhost or a loopback address.</small>
        {/if}
        <div class="fields">
          <label>SMTP username
            <input bind:value={emailUsername} disabled={clearUsername} autocomplete="off"
              placeholder={selected?.email?.usernameSet ? 'Leave blank to keep the saved username' : 'Optional'} />
          </label>
          <label>SMTP password
            <input type="password" bind:value={emailPassword} disabled={clearPassword} autocomplete="new-password"
              placeholder={selected?.email?.passwordSet ? 'Leave blank to keep the saved password' : 'Optional'} />
          </label>
        </div>
        {#if selected?.email?.usernameSet}
          <label class="check"><input type="checkbox" bind:checked={clearUsername} /> Clear saved username</label>
        {/if}
        {#if selected?.email?.passwordSet}
          <label class="check"><input type="checkbox" bind:checked={clearPassword} /> Clear saved password</label>
        {/if}
        <div class="fields">
          <label>From address <input bind:value={emailFrom} required placeholder="Bonnyread <bonnyread@example.com>" /></label>
          <label>Reply-To address <input bind:value={emailReplyTo} placeholder="Optional" /></label>
        </div>
        <label>To addresses (one per line)
          <textarea bind:value={emailTo} rows="2" required placeholder="you@example.com"></textarea>
        </label>
        {@render templateEditor()}
      {:else if messageForm(driver)}
        {@const form = messageForm(driver)!}
        {#if form.note}<small>{form.note}</small>{/if}
        <label>{form.url.label}
          <input type="url" bind:value={urls} autocomplete="off" required={form.url.required && !selected?.urlsSet}
            placeholder={selected?.urlsSet ? 'Leave blank to keep the saved URL' : form.url.placeholder} />
        </label>
        <div class="fields">
          {#if form.token}
            <label>{form.token.label}
              <input type="password" bind:value={accessToken} disabled={clearAccessToken} autocomplete="new-password" maxlength="1024"
                required={form.token.required && !selected?.message?.accessTokenSet}
                placeholder={selected?.message?.accessTokenSet ? 'Leave blank to keep the saved token' : form.token.placeholder} />
            </label>
          {/if}
          {#if form.recipient}
            <label>{form.recipient.label}
              <input bind:value={recipient} autocomplete="off" maxlength="64" required={form.recipient.required && !selected?.message?.recipientSet}
                placeholder={selected?.message?.recipientSet ? 'Leave blank to keep the saved value' : form.recipient.placeholder} />
            </label>
          {/if}
          {#if form.priority}
            <label>Priority
              <select bind:value={priority}>
                <option value="">Service default</option>
                {#each Array.from({ length: form.priority[1] - form.priority[0] + 1 }, (_, i) => form.priority![0] + i) as level (level)}
                  <option value={String(level)}>{level}</option>
                {/each}
              </select>
            </label>
          {/if}
        </div>
        {#if form.token && !form.token.required && selected?.message?.accessTokenSet}
          <label class="check"><input type="checkbox" bind:checked={clearAccessToken} /> Clear saved token</label>
        {/if}
        {#if form.tags}
          <label>Tags <input bind:value={tags} placeholder={form.tags} /></label>
        {/if}
        {#if form.paths}
          <label>Path mappings (one "from => to" per line)
            <textarea bind:value={pathMappings} rows="3" placeholder="/library => /data"></textarea>
          </label>
        {/if}
        {#if templated(driver)}{@render templateEditor()}{/if}
      {:else if driver === 'alertmanager'}
        <label>Alertmanager URLs (one per line)
          <textarea bind:value={urls} rows="3" required={!selected?.urlsSet}
            placeholder={selected?.urlsSet ? 'Leave blank to keep the saved URLs' : 'https://alerts.example'}></textarea>
        </label>
        <label>Minimum severity
          <select bind:value={severity}>
            {#each severities as level (level)}<option value={level}>{level}</option>{/each}
          </select>
        </label>
      {:else}
        <label>Executable path <input bind:value={scriptPath} required placeholder="/absolute/path/on/server" /></label>
        <label>Arguments (one per line)
          <textarea bind:value={argumentsText} rows="3" disabled={clearArguments}
            placeholder={selected?.scriptArgumentsSet ? 'Leave blank to keep the saved arguments' : ''}></textarea>
        </label>
        {#if selected?.scriptArgumentsSet}
          <label class="check"><input type="checkbox" bind:checked={clearArguments} /> Clear saved arguments</label>
        {/if}
        <label>Timeout in seconds <input type="number" bind:value={timeout} min="1" max="60" required /></label>
      {/if}

      <label class="check"><input type="checkbox" bind:checked={enabled} /> Enabled</label>
      {#if driver !== 'alertmanager'}
        {#if !selected}
          <label class="check"><input type="checkbox" bind:checked={personal} /> Use my permissions for delivery</label>
        {/if}
        <fieldset>
          <legend>Event subscriptions</legend>
          <datalist id="notification-event-catalog">
            {#each catalog as event (event.id)}<option value={event.id}>{event.description}</option>{/each}
          </datalist>
          {#each subscriptions as sub, index (sub.key)}
            <div class="subscription">
              <label>Event pattern
                <input bind:value={sub.pattern} list="notification-event-catalog" placeholder="file.imported or download.*" required />
              </label>
              <details>
                <summary>Subscription filters</summary>
                <div class="fields">
                  <label>Media kinds <input bind:value={sub.kinds} placeholder="movie" /></label>
                  <label>Tags <input bind:value={sub.tags} placeholder="Comma-separated tags" /></label>
                  <label>Slots <input bind:value={sub.slots} placeholder="Comma-separated slots" /></label>
                  <label>Minimum event severity
                    <select bind:value={sub.severity}>
                      <option value="">Any</option>
                      {#each severities as level (level)}<option value={level}>{level}</option>{/each}
                    </select>
                  </label>
                </div>
                {#if personal}
                  <label class="check"><input type="checkbox" bind:checked={sub.ownOnly} /> My events only</label>
                {/if}
              </details>
              <button type="button" class="button secondary" onclick={() => subscriptions.splice(index, 1)}>Remove subscription</button>
            </div>
          {/each}
          <button type="button" class="button secondary" onclick={() => subscriptions.push(subscription())} disabled={subscriptions.length >= 50}>Add subscription</button>
        </fieldset>
      {/if}

      <div class="actions">
        <button type="submit" class="button" disabled={busy}>Save notification</button>
        <button type="button" class="button secondary" onclick={closeEditor} disabled={busy}>Cancel</button>
      </div>
    </form>
  {/if}

  {#if confirmation && (confirmation.driver !== 'script' || scriptOwner)}
    <div class="notification-form">
      <p>Delete {confirmation.name} and its delivery history?</p>
      <div class="actions">
        <button type="button" class="button secondary" disabled={busy} onclick={() => {
          const target = confirmation;
          if (target) void run(() => remove(target));
        }}>Delete notification</button>
        <button type="button" class="button secondary" disabled={busy} onclick={() => { confirmation = undefined; }}>Cancel deletion</button>
      </div>
    </div>
  {/if}

  {#if targets.length}
    <ul class="notification-list">
      {#each targets as target (target.id)}
        {@const canChangeTarget = target.driver !== 'script' || scriptOwner}
        <li class="record">
          <div>
            <strong>{target.name}</strong>
            <p class="subtle">{labels[target.driver]} · {target.enabled ? 'Enabled' : 'Disabled'}
              {#if target.ownerUserId} · User-owned{/if}
            </p>
            {#if target.lastError && failureLabels[target.lastError]}
              <p>{failureLabels[target.lastError]}</p>
            {/if}
          </div>
          <div class="actions">
            {#if canChangeTarget && can(principal, 'notification:update')}
              <button type="button" class="button secondary" disabled={busy} onclick={() => open(target)}>Edit</button>
            {/if}
            {#if canChangeTarget && can(principal, 'notification:execute')}
              <button type="button" class="button secondary" disabled={busy} onclick={() => void run(() => sendTest(target))}>Send test</button>
            {/if}
            <button type="button" class="button secondary" disabled={busy} onclick={() => void run(() => showHistory(target))}>Delivery history</button>
            {#if canChangeTarget && can(principal, 'notification:delete')}
              <button type="button" class="button secondary" disabled={busy} onclick={() => { confirmation = target; }}>Delete</button>
            {/if}
          </div>
        </li>
      {/each}
    </ul>
  {:else if loaded}
    <p class="empty">No notification connections.</p>
  {/if}

  {#if history}
    <div class="notification-history">
      <header class="panel-head">
        <h3>Deliveries for {history.name}</h3>
        <button type="button" class="button secondary" onclick={() => { history = undefined; }}>Close history</button>
      </header>
      {#if deliveries.length}
        <ul class="notification-list">
          {#each deliveries as delivery (delivery.id)}
            <li class="delivery">
              <strong>{delivery.eventType}</strong>
              <span>{delivery.status}{delivery.httpStatus ? ` · HTTP ${delivery.httpStatus}` : ''}</span>
              <time datetime={delivery.updatedAt}>{new Date(delivery.updatedAt).toLocaleString()}</time>
              {#if delivery.error && failureLabels[delivery.error]}<p>{failureLabels[delivery.error]}</p>{/if}
              {#if delivery.output}<pre>{delivery.output}</pre>{/if}
            </li>
          {/each}
        </ul>
      {:else}
        <p class="empty">No deliveries.</p>
      {/if}
    </div>
  {/if}
</section>

<style>
  .notification-form, .notification-history { margin-block: 1rem; }
  .notification-form, .fields, .subscription { display: grid; gap: .75rem; }
  .fields { grid-template-columns: repeat(auto-fit, minmax(min(100%, 13rem), 1fr)); }
  label { display: grid; gap: .25rem; min-width: 0; }
  input:not([type=checkbox]), select, textarea { width: 100%; box-sizing: border-box; }
  .check { display: flex; align-items: center; gap: .5rem; }
  .actions { display: flex; flex-wrap: wrap; gap: .5rem; }
  fieldset { display: grid; gap: .75rem; min-width: 0; }
  fieldset > button, .subscription > button { justify-self: start; }
  .subscription { padding-block: .5rem; }
  .notification-list { padding: 0; margin: .75rem 0; list-style: none; display: grid; gap: .75rem; }
  .notification-list .record { display: flex; flex-wrap: wrap; gap: .75rem; justify-content: space-between; }
  .notification-list p { margin: .25rem 0; }
  .delivery { display: grid; gap: .25rem; }
  .delivery time { font-size: .875rem; }
  pre { white-space: pre-wrap; overflow-wrap: anywhere; }
  .variables { margin: .5rem 0; padding-left: 1rem; display: grid; gap: .25rem; }
  .preview { display: grid; gap: .5rem; }
  .preview iframe { width: 100%; min-height: 12rem; border: 1px solid currentColor; background: #fff; }
</style>
