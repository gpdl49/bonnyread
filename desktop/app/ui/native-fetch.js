// Native transport for the bundled UIs (API-074, API-080). Requests to this
// app's own origin under /api/ go to the Rust `api_request` command, which
// adds the device bearer. The credential never reaches JavaScript.
(() => {
  if (window.__BR_NATIVE__) return;
  window.__BR_NATIVE__ = true;
  window.__BR_BASE__ = '';
  const invoke = (cmd, args) => window.__TAURI_INTERNALS__.invoke(cmd, args);
  const original = window.fetch.bind(window);

  const toBase64 = (buffer) => {
    const bytes = new Uint8Array(buffer);
    let binary = '';
    for (let i = 0; i < bytes.length; i += 0x8000) {
      binary += String.fromCharCode.apply(null, bytes.subarray(i, i + 0x8000));
    }
    return btoa(binary);
  };
  const fromBase64 = (text) => {
    const binary = atob(text);
    const bytes = new Uint8Array(binary.length);
    for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
    return bytes;
  };

  window.fetch = async (input, init) => {
    const request = new Request(input, init);
    const url = new URL(request.url);
    if (url.origin !== window.location.origin || !url.pathname.startsWith('/api/')) {
      return original(input, init);
    }
    const headers = [];
    request.headers.forEach((value, name) => headers.push([name, value]));
    const hasBody = request.method !== 'GET' && request.method !== 'HEAD';
    const body = hasBody ? toBase64(await request.arrayBuffer()) : null;
    let reply;
    try {
      reply = await invoke('api_request', {
        method: request.method,
        path: url.pathname + url.search,
        headers,
        body: body && body.length ? body : null
      });
    } catch (error) {
      throw new TypeError(error && error.message ? error.message : 'The server is unreachable.');
    }
    const nullBody = reply.status === 204 || reply.status === 304 || request.method === 'HEAD';
    return new Response(nullBody ? null : fromBase64(reply.body), {
      status: reply.status,
      headers: reply.headers
    });
  };

  // Server-sent events need a streaming native command; until then the web
  // UI falls back to polling (its EventSource path reports closed).
  window.EventSource = undefined;
})();
