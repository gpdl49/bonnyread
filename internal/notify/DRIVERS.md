# Notification drivers

Built-in notification targets (`docs/spec/12-platform.md` PLT-079). Webhook, script, Alertmanager and email are described
in PLT-082–090 and PLT-155. This file covers the chat, push and Kavita drivers in `messages.go`.

All of them:

- render the event with the target's template (the default, or a per-event override; PLT-154) except Kavita, which
  sends no message;
- go through `internal/platform/httpx` with the notification policy (10 s timeout, optional outbound proxy) and never store or
  log response bodies;
- treat a 2xx reply as sent and retry anything else, including an unreachable server, under the target backoff
  (PLT-078), the same as webhooks;
- fail without sending when the stored settings no longer validate (`message_settings_invalid`).

The access token and recipient are write-only. The API returns only `accessTokenSet` and `recipientSet`, the values
are added to the log redaction set, and backup sanitisation clears them.

| Driver | URL | Access token | Recipient | Request |
|---|---|---|---|---|
| `discord` | Incoming-webhook URL (required) | none | none | `POST <url>` with one embed (title ≤ 256, description ≤ 4096) and `allowed_mentions.parse = []`, so event text cannot ping anyone. |
| `slack` | Incoming-webhook URL (required) | none | none | `POST <url>` with `text`. `&`, `<` and `>` are escaped so event text cannot add mentions or links. |
| `telegram` | Bot API URL (default `https://api.telegram.org`) | bot token (required) | chat ID or `@channel` (required) | `POST <url>/bot<token>/sendMessage` with `chat_id`, plain `text` (no parse mode, ≤ 4096) and link previews off. |
| `ntfy` | Server URL (required) | access token (optional, sent as `Authorization: Bearer`) | topic (required) | JSON publish `POST <url>` with `topic`, `title`, `message`, optional `priority` (1–5) and `tags`. |
| `gotify` | Server URL (required) | application token (required, `X-Gotify-Key`) | none | `POST <url>/message` with `title`, `message`, optional `priority` (0–10). |
| `pushover` | API URL (default `https://api.pushover.net`) | application token (required) | user or group key (required) | `POST <url>/1/messages.json` with `token`, `user`, `title` (≤ 250), `message` (≤ 1024), optional `priority` (−2 to 1; emergency priority 2 needs retry settings and is refused). |
| `apprise` | Full Apprise API notify URL, for example `http://apprise:8000/notify/apprise` (required) | none | none | `POST <url>` with `title`, `body`, `type` (`warning` for `health.failed`, `success` for `health.restored`, otherwise `info`) and optional `tag` (comma-joined: any of the tags). |
| `kavita` | Kavita server URL (required) | API key (required) | none | `POST <url>/api/Plugin/authenticate?apiKey=…&pluginName=Bonnyread`, then `POST <url>/api/Library/scan-all` with the returned bearer token. A test send runs the same scan. |
| `plex` | Plex server URL (required) | Plex token (required, `X-Plex-Token`) | none | Media-server refresh (IMP-078, below): `GET <url>/library/sections`, then `GET <url>/library/sections/<key>/refresh?path=<folder>` for each changed folder in that section's location. |
| `jellyfin`, `emby` | Server URL (required) | API key (required; Jellyfin `Authorization: MediaBrowser Token=…`, Emby `X-Emby-Token`) | none | Media-server refresh: `POST <url>/Library/Media/Updated` with `Updates` of `{Path, UpdateType: Modified or Deleted}`. A test send reads `/System/Info`. |
| `kodi` | Kodi web server URL (required) | optional `user:password` (HTTP basic) | none | Media-server refresh: JSON-RPC `POST <url>/jsonrpc` with `VideoLibrary.Scan` and a `directory` per changed folder, then `VideoLibrary.Clean` after deletions. A test send calls `JSONRPC.Ping`. A JSON-RPC error is retried. |

The media-server refresh drivers send no message and accept no templates. Their message settings add `pathMappings`
(`from` and `to` absolute prefixes, at most 20; the longest match wins). Their deliveries carry the changed files of
`file.imported`, `file.upgraded` and `file.deleted` events; an in-place import creates no delivery. Each delivery job
waits 10 seconds, and the first to run sends the deduplicated paths of every pending delivery of its target and closes
them. Plex fails with `no_matching_library` when no section contains a changed folder.

Verification: each driver is covered by fixture HTTP servers in `messages_test.go` (request shape, headers, failure
handling, template overrides and one routed delivery), by `internal/app/notification_message_test.go` (API
validation, write-only fields) and by `web/e2e/notify-messages.spec.ts` (Telegram through the settings UI). None has
been exercised against the live services.
