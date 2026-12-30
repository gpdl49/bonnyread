<script lang="ts">
  import { roleLabels } from '$lib/security/permissions';
  import QuotaForm from './QuotaForm.svelte';
  import {
    describeQuota,
    describeRoles,
    isOwnerActor,
    policyAccess,
    policyKindLabels,
    policyKinds,
    quotaSubjects,
    slotRoles,
    subjectLabel,
    type PolicyKind,
    type QuotaSubject,
    type RequestPolicy,
    type SlotRole
  } from './policy.svelte';

  let { policy }: { policy: RequestPolicy } = $props();

  const access = $derived(policy.access);
  const owner = $derived(isOwnerActor(policy.principal));
  const unit = $derived(policy.kind === 'tv' ? 'seasons' : 'movies');
  // Kinds with a quota section this principal may read.
  const quotaKinds = $derived(policyKinds.filter((kind) => {
    const levels = policyAccess(policy.support, policy.principal, kind);
    return levels.defaults !== 'none' || levels.overrides !== 'none';
  }));
  let editing = $state<QuotaSubject | ''>('');
  let editingOverride = $state(false);

  /** Only an Owner may change the Owner default (IAM-073). */
  function editable(subject: QuotaSubject) {
    return access.defaults === 'write' && (subject !== 'owner' || owner);
  }

  const overrideEditable = $derived(access.overrides === 'write' && Boolean(policy.user) && (policy.user?.role !== 'owner' || owner));

  // Slot rights draft: null inherits the built-in list.
  let rightsOpen = $state(false);
  let requestable = $state<'inherit' | 'custom'>('inherit');
  let auto = $state<'inherit' | 'custom'>('inherit');
  let requestableRoles = $state<SlotRole[]>([]);
  let autoRoles = $state<SlotRole[]>([]);

  function openRights() {
    const slot = policy.slot;
    if (!slot) return;
    requestable = slot.configured.requestableBy === null ? 'inherit' : 'custom';
    auto = slot.configured.autoApproveFor === null ? 'inherit' : 'custom';
    requestableRoles = [...(slot.configured.requestableBy ?? slot.effective.requestableBy)];
    autoRoles = [...(slot.configured.autoApproveFor ?? slot.effective.autoApproveFor)];
    rightsOpen = true;
  }

  async function saveRights(event: SubmitEvent) {
    event.preventDefault();
    const order = (roles: SlotRole[]) => slotRoles.filter((role) => roles.includes(role));
    if (await policy.saveSlot({
      requestableBy: requestable === 'inherit' ? null : order(requestableRoles),
      autoApproveFor: auto === 'inherit' ? null : order(autoRoles)
    })) rightsOpen = false;
  }

  function chooseKind(kind: PolicyKind) {
    editing = '';
    editingOverride = false;
    void policy.selectKind(kind);
  }
</script>

<section class="panel lower-panel" aria-labelledby="request-policy-title">
  <header class="panel-head">
    <h2 id="request-policy-title">Request policy</h2>
    <button type="button" class="button secondary" disabled={policy.busy !== ''} onclick={() => policy.load()}>Reload policy</button>
  </header>

  {#if quotaKinds.length}
    <fieldset class="kinds">
      <legend>Quota media kind</legend>
      {#each quotaKinds as kind (kind)}
        <label><input type="radio" name="policy-kind" value={kind} checked={policy.kind === kind} disabled={policy.busy !== ''}
          onchange={() => chooseKind(kind)} /> {policyKindLabels[kind]}</label>
      {/each}
    </fieldset>
  {/if}

  {#if access.defaults !== 'none'}
    <section class="part" aria-labelledby="quota-defaults-title">
      <h3 id="quota-defaults-title">{policyKindLabels[policy.kind]} quota defaults</h3>
      <p class="detail">Requests have no limit by default. The limit for everyone applies unless a user or role has its own setting.
        A user override takes priority over role settings. Of the user's configured roles, the most generous limit applies.</p>
      {#if policy.errors.defaults}<p class="empty" role="alert">{policy.errors.defaults}</p>{/if}
      {#if policy.notices.defaults}<p class="empty" role="status">{policy.notices.defaults}</p>{/if}
      {#if policy.defaultsLoaded}
        <ul class="records" aria-label="Quota defaults">
          {#each quotaSubjects as subject (subject)}
            {@const label = subjectLabel(subject)}
            {@const configured = policy.defaults[subject] ?? null}
            <li class="record">
              <div>
                <div class="record-top"><strong>{label}</strong></div>
                <p class="detail">{subject === 'global' && !configured ? 'No limit (default)' : describeQuota(policy.kind, configured)}</p>
                {#if editing === subject}
                  <QuotaForm label={`${label} quota`} {unit} initial={configured} busy={policy.busy !== ''}
                    saving={policy.busy === `default:${subject}`} save={(setting) => policy.saveDefault(subject, setting)}
                    cancel={() => (editing = '')} />
                {/if}
              </div>
              {#if editable(subject) && editing !== subject}
                <div class="policy-actions">
                  <button type="button" class="button secondary" disabled={policy.busy !== ''}
                    aria-label={`Edit ${label} quota`} onclick={() => (editing = subject)}>Edit</button>
                  {#if configured}
                    <button type="button" class="button secondary" disabled={policy.busy !== ''}
                      aria-label={subject === 'global' ? 'Clear quota for everyone' : `Restore inherited ${label} quota`} onclick={() => policy.saveDefault(subject, null)}>
                      {policy.busy === `default:${subject}` ? 'Clearing…' : subject === 'global' ? 'Clear limit' : 'Restore inherited'}
                    </button>
                  {/if}
                </div>
              {/if}
            </li>
          {/each}
        </ul>
        {#if access.defaults === 'write' && !owner}<p class="detail">Only an Owner can change the Owner default.</p>{/if}
      {:else if !policy.errors.defaults}
        <p class="empty" role="status">Loading quota defaults…</p>
      {/if}
    </section>
  {/if}

  {#if access.overrides !== 'none'}
    <section class="part" aria-labelledby="quota-override-title">
      <h3 id="quota-override-title">{policyKindLabels[policy.kind]} quota override for one user</h3>
      {#if policy.errors.overrides}<p class="empty" role="alert">{policy.errors.overrides}</p>{/if}
      {#if policy.notices.overrides}<p class="empty" role="status">{policy.notices.overrides}</p>{/if}
      <div class="field-row">
        <label for="policy-user">User</label>
        <select id="policy-user" value={policy.userId} disabled={policy.busy !== ''}
          onchange={(event) => { editingOverride = false; void policy.selectUser(event.currentTarget.value); }}>
          <option value="">Choose a user</option>
          {#each policy.users as user (user.id)}
            <option value={user.id}>{user.username} ({roleLabels[user.role]}{user.disabled ? ', disabled' : ''})</option>
          {/each}
        </select>
      </div>
      {#if policy.user && policy.override !== undefined}
        <p class="detail" aria-label="Current override">{policy.user.username}: {policy.override ? describeQuota(policy.kind, policy.override) : 'Inherits from role settings or the limit for everyone'}</p>
        {#if editingOverride}
          <QuotaForm label={`Quota override for ${policy.user.username}`} {unit} initial={policy.override} busy={policy.busy !== ''}
            saving={policy.busy === 'override'} save={(setting) => policy.saveOverride(setting)} cancel={() => (editingOverride = false)} />
        {:else if overrideEditable}
          <div class="policy-actions start">
            <button type="button" class="button secondary" disabled={policy.busy !== ''} onclick={() => (editingOverride = true)}>
              {policy.override ? 'Edit override' : 'Set override'}
            </button>
            {#if policy.override}
              <button type="button" class="button secondary" disabled={policy.busy !== ''} onclick={() => policy.saveOverride(null)}>Remove override</button>
            {/if}
          </div>
        {:else if access.overrides === 'write'}
          <p class="detail">Only an Owner can change an Owner's quota.</p>
        {/if}
      {/if}
    </section>
  {/if}

  {#if access.slotRights !== 'none'}
    <section class="part" aria-labelledby="slot-rights-title">
      <h3 id="slot-rights-title">TV request rights</h3>
      {#if policy.errors.slot}<p class="empty" role="alert">{policy.errors.slot}</p>{/if}
      {#if policy.notices.slot}<p class="empty" role="status">{policy.notices.slot}</p>{/if}
      {#if policy.slot === null}
        <p class="empty">No TV request slot is available to you. It exists once a TV library folder is configured.</p>
      {:else if policy.slot}
        <dl class="rights" aria-label="Effective TV request rights">
          <dt>Can request</dt>
          <dd>{describeRoles(policy.slot.effective.requestableBy)}{policy.slot.configured.requestableBy === null ? ' (built-in)' : ''}</dd>
          <dt>Approved automatically</dt>
          <dd>{describeRoles(policy.slot.effective.autoApproveFor)}{policy.slot.configured.autoApproveFor === null ? ' (built-in)' : ''}</dd>
        </dl>
        {#if rightsOpen}
          <form class="lookup rights-form" aria-label="TV request rights" onsubmit={saveRights}>
            {@render roleList('Can request', 'requestable', requestable, (mode) => (requestable = mode), requestableRoles, (roles) => (requestableRoles = roles))}
            {@render roleList('Approved automatically', 'auto', auto, (mode) => (auto = mode), autoRoles, (roles) => (autoRoles = roles))}
            <div class="field-row">
              <button class="button primary" disabled={policy.busy !== ''}>{policy.busy === 'slot' ? 'Saving…' : 'Save request rights'}</button>
              <button type="button" class="button secondary" disabled={policy.busy !== ''} onclick={() => (rightsOpen = false)}>Cancel</button>
            </div>
          </form>
        {:else if access.slotRights === 'write'}
          <div class="policy-actions start">
            <button type="button" class="button secondary" disabled={policy.busy !== ''} onclick={openRights}>Edit request rights</button>
          </div>
        {/if}
      {:else if !policy.errors.slot}
        <p class="empty" role="status">Loading request rights…</p>
      {/if}
    </section>
  {/if}
</section>

{#snippet roleList(legend: string, name: string, mode: 'inherit' | 'custom', setMode: (mode: 'inherit' | 'custom') => void,
  roles: SlotRole[], setRoles: (roles: SlotRole[]) => void)}
  <fieldset>
    <legend>{legend}</legend>
    <label><input type="radio" name="{name}-mode" checked={mode === 'inherit'} onchange={() => setMode('inherit')} /> Built-in roles</label>
    <label><input type="radio" name="{name}-mode" checked={mode === 'custom'} onchange={() => setMode('custom')} /> Chosen roles</label>
    {#if mode === 'custom'}
      <div class="roles">
        {#each slotRoles as role (role)}
          <label><input type="checkbox" checked={roles.includes(role)} aria-label={`${legend}: ${roleLabels[role]}`}
            onchange={(event) => setRoles(event.currentTarget.checked ? [...roles, role] : roles.filter((held) => held !== role))} />
            {roleLabels[role]}</label>
        {/each}
      </div>
      {#if !roles.length}<small class="field-hint">No role will have this right.</small>{/if}
    {/if}
  </fieldset>
{/snippet}

<style>
  .lower-panel { margin-top: 20px; }
  .part { margin-top: 16px; }
  .kinds, fieldset { display: flex; flex-wrap: wrap; gap: 12px; border: 0; padding: 0; margin: 8px 0; }
  .roles { display: flex; flex-wrap: wrap; gap: 10px; width: 100%; }
  .policy-actions { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 8px; }
  .policy-actions.start { justify-content: flex-start; }
  .rights { display: grid; grid-template-columns: max-content 1fr; gap: 4px 12px; }
  .rights dd { margin: 0; }
  .rights-form { display: grid; gap: 6px; }
</style>
