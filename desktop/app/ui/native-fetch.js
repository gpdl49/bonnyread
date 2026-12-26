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

  // EventSource over the native transport (API-060, API-065, API-080). The
  // Rust side holds the connection with the bearer and reconnects with
  // Last-Event-ID, so replay and `reset` work as in a browser.
  class NativeEventSource extends EventTarget {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSED = 2;
    constructor(input, options) {
      super();
      this.CONNECTING = 0;
      this.OPEN = 1;
      this.CLOSED = 2;
      this.url = new URL(input, window.location.href).href;
      this.withCredentials = Boolean(options && options.withCredentials);
      this.readyState = 0;
      this.onopen = null;
      this.onmessage = null;
      this.onerror = null;
      const url = new URL(this.url);
      if (url.origin !== window.location.origin || !url.pathname.startsWith('/api/v1/events')) {
        throw new SyntaxError('The native EventSource serves only this app\'s event stream.');
      }
      // Resolved lazily: Tauri's global API may load after this script.
      const Channel = window.__TAURI__ && window.__TAURI__.core && window.__TAURI__.core.Channel;
      if (!Channel) {
        setTimeout(() => this._fail());
        return;
      }
      const channel = new Channel();
      channel.onmessage = (message) => this._receive(message);
      invoke('events_open', { path: url.pathname + url.search, lastEventId: null, onEvent: channel })
        .then((id) => {
          this._id = id;
          if (this.readyState === 2) invoke('events_close', { id });
        })
        .catch(() => this._fail());
    }
    _dispatch(event) {
      const handler = this['on' + event.type];
      if (typeof handler === 'function') handler.call(this, event);
      this.dispatchEvent(event);
    }
    _receive(message) {
      if (this.readyState === 2) return;
      if (message.kind === 'open') {
        this.readyState = 1;
        this._dispatch(new Event('open'));
      } else if (message.kind === 'error') {
        this.readyState = 0;
        this._dispatch(new Event('error'));
      } else if (message.kind === 'event') {
        const event = new MessageEvent(message.event, {
          data: message.data,
          lastEventId: message.id,
          origin: window.location.origin
        });
        if (message.event === 'message') {
          if (typeof this.onmessage === 'function') this.onmessage(event);
          this.dispatchEvent(event);
        } else {
          this.dispatchEvent(event);
        }
      }
    }
    _fail() {
      this.readyState = 2;
      this._dispatch(new Event('error'));
    }
    close() {
      this.readyState = 2;
      if (this._id !== undefined) invoke('events_close', { id: this._id });
    }
  }
  window.EventSource = NativeEventSource;
})();
