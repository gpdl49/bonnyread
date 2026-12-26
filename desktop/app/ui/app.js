// First-run and server screens (E1.8, API-083, API-088, API-104).
const { invoke } = window.__TAURI__.core;
const $ = (id) => document.getElementById(id);
const show = (id, visible) => { $(id).hidden = !visible; };

function status(text) { $('status').textContent = text; }
function error(err) {
  const message = err && err.message ? err.message : String(err);
  $('error').textContent = message;
  show('error', Boolean(message));
}

async function busy(text, action) {
  status(text);
  error('');
  try { return await action(); } catch (err) { error(err); return undefined; } finally { status(''); }
}

async function refresh() {
  const state = await busy('Checking the local server…', () => invoke('desktop_state'));
  if (!state) return;
  renderServers(state);
  const local = state.profiles.find((p) => p.local);
  show('service', false);
  if (state.service === null || state.service === undefined) return;
  if (state.service !== 'running') {
    show('service', true);
    const installed = state.service !== 'not-installed';
    $('service-text').textContent = installed
      ? 'The local Bonnyread service is stopped.'
      : 'The local Bonnyread service is not installed.';
    $('service-action').textContent = installed ? 'Start service' : 'Install and start service';
    $('service-action').onclick = () => startService(!installed);
    return;
  }
  if (!local) await pairLocal();
}

async function startService(install) {
  const state = await busy(install ? 'Installing the service…' : 'Starting the service…',
    () => invoke('ensure_service', { install }));
  if (state === 'running') { show('service', false); await pairLocal(); }
}

async function pairLocal() {
  const step = await busy('Pairing with the local server…', () => invoke('begin_local_pairing'));
  if (!step) return;
  if (step.step === 'create-owner') {
    $('owner-server').textContent = `${step.server.name} ${step.server.version}`;
    show('owner', true);
    $('owner-username').focus();
  } else if (step.step === 'sign-in') {
    show('signin', true);
  } else {
    await open(step.profile.serverId);
  }
}

$('owner-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  if ($('owner-password').value !== $('owner-repeat').value) { error('The passwords do not match.'); return; }
  const created = await busy('Creating the Owner…', () => invoke('complete_owner', {
    username: $('owner-username').value, password: $('owner-password').value
  }));
  $('owner-password').value = '';
  $('owner-repeat').value = '';
  if (!created) {
    // A failed completion needs a fresh pairing request.
    show('owner', false);
    await pairLocal();
    return;
  }
  show('owner', false);
  if (created.recoveryCodes.length) {
    $('codes-list').replaceChildren(...created.recoveryCodes.map((code) => {
      const li = document.createElement('li'); li.textContent = code; return li;
    }));
    show('codes', true);
    $('codes-done').onclick = () => { $('codes-list').replaceChildren(); show('codes', false); open(created.profile.serverId); };
  } else {
    await open(created.profile.serverId);
  }
});

async function open(serverId) {
  status('Connecting…');
  error('');
  try {
    await invoke('connect', { serverId });
    await invoke('open_web_ui');
  } catch (err) {
    status('');
    error(err);
    if (err && err.code === 'incompatible-server') offerBrowser(serverId);
  }
}

function offerBrowser(serverId) {
  const button = document.createElement('button');
  button.textContent = 'Open in browser';
  button.onclick = () => invoke('open_in_browser', { serverId }).catch(error);
  $('error').append(' ', button);
}

function renderServers(state) {
  const list = $('server-list');
  list.replaceChildren(...state.profiles.map((profile) => {
    const li = document.createElement('li');
    const name = document.createElement('strong');
    name.textContent = profile.name + (profile.local ? ' (this computer)' : '');
    const url = document.createElement('div');
    url.textContent = profile.urls.join(', ');
    const connect = document.createElement('button');
    connect.textContent = profile.serverId === state.active ? 'Open' : 'Switch';
    connect.onclick = () => open(profile.serverId);
    const browser = document.createElement('button');
    browser.textContent = 'Open in browser';
    browser.onclick = () => invoke('open_in_browser', { serverId: profile.serverId }).catch(error);
    const forget = document.createElement('button');
    forget.textContent = 'Forget';
    forget.onclick = async () => {
      if (!confirm(`Forget ${profile.name}? Its device credential is removed from the keychain.`)) return;
      await busy('Removing…', () => invoke('forget_profile', { serverId: profile.serverId }));
      async function pendingLink() {
  if (new URLSearchParams(window.location.search).get('link') !== 'pair') return false;
  const link = await invoke('pending_link').catch(() => null);
  if (!link) return false;
  $('link-server').textContent = link.serverId;
  $('link-urls').textContent = link.urls.join(', ');
  show('link-fingerprint', Boolean(link.fingerprint));
  if (link.fingerprint) $('link-fingerprint').querySelector('code').textContent = link.fingerprint;
  show('link', true);
  const answer = (accept) => async () => {
    show('link', false);
    const profile = await busy(accept ? 'Pairing…' : '', () => invoke('confirm_pending_link', { accept }));
    if (profile) await open(profile.serverId);
    else refresh();
  };
  $('link-accept').onclick = answer(true);
  $('link-reject').onclick = answer(false);
  return true;
}

pendingLink().then((handled) => { if (!handled) refresh(); });
    };
    li.append(name, url, connect, browser, forget);
    return li;
  }));
  if (!state.profiles.length) {
    const li = document.createElement('li');
    li.textContent = 'No servers yet.';
    list.append(li);
  }
}

$('add-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  const profile = await busy('Pairing…', () => invoke('add_remote', {
    url: $('add-url').value, code: $('add-code').value, fingerprint: $('add-fingerprint').value || null
  }));
  $('add-code').value = '';
  if (profile) { $('add').open = false; await open(profile.serverId); }
});

async function pendingLink() {
  if (new URLSearchParams(window.location.search).get('link') !== 'pair') return false;
  const link = await invoke('pending_link').catch(() => null);
  if (!link) return false;
  $('link-server').textContent = link.serverId;
  $('link-urls').textContent = link.urls.join(', ');
  show('link-fingerprint', Boolean(link.fingerprint));
  if (link.fingerprint) $('link-fingerprint').querySelector('code').textContent = link.fingerprint;
  show('link', true);
  const answer = (accept) => async () => {
    show('link', false);
    const profile = await busy(accept ? 'Pairing…' : '', () => invoke('confirm_pending_link', { accept }));
    if (profile) await open(profile.serverId);
    else refresh();
  };
  $('link-accept').onclick = answer(true);
  $('link-reject').onclick = answer(false);
  return true;
}

pendingLink().then((handled) => { if (!handled) refresh(); });
