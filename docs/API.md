# RTMP Relay — API Contract (v1)

All API routes are under `/api/v1`. Request and response bodies are JSON
(`Content-Type: application/json`) unless noted. Errors use a non-2xx status with
body `{ "error": "message" }` (unknown API routes return `404` and wrong methods
return `405` with an `Allow` header, both as JSON). Request bodies are decoded
strictly: unknown fields and trailing data are rejected with `400`.

## Authentication

- `POST /api/v1/auth/login` — body `{ "username": string, "password": string }`
  - `200` → `{ "token": "<jwt>", "user": User }`
  - Also sets cookie `rtmp_relay_token` (HttpOnly, SameSite=Lax, Path=/, 24h).
  - `401` invalid credentials, `403` account disabled.
  - `429` too many failed login attempts (`Retry-After` header, seconds); the
    limit applies per client IP and per username.
  - Must be sent as `Content-Type: application/json` from the same origin;
    cross-origin / non-JSON requests are rejected with `403` (CSRF guard).
- `POST /api/v1/auth/logout` → `200 { "ok": true }` (clears cookie and revokes
  every JWT previously issued to the authenticated user).
- `GET /api/v1/auth/me` → `200 { "user": User }`.

Every other `/api/v1/*` route requires either the `rtmp_relay_token` cookie or
`Authorization: Bearer <jwt>`. The frontend should send cookies
(`credentials: "include"` / `"same-origin"`). Unauthenticated → `401`.
`?token=<jwt>` is accepted **only** on the WebSocket (`/api/v1/ws`) and
HTTP-FLV (`/live/...`) endpoints, never on REST routes.

Tokens are versioned: logging out or resetting the user's password invalidates
all previously issued tokens for that account. Deactivating or deleting a user
invalidates tokens and kicks live streams / WebSocket sessions immediately.

`User`:

```json
{ "id": 1, "username": "admin", "role": "admin", "is_active": true, "created_at": "2026-12-22T10:00:00Z" }
```

`role` is `"admin"` or `"user"`.

## Server info

- `GET /api/v1/server-info` (any logged-in user) →

```json
{ "public_domain": "stream.example.com", "rtmp_enabled": true, "rtmp_port": 1935, "rtmps_enabled": false, "rtmps_port": 1936 }
```

OBS server URLs are `rtmp://<public_domain>:<rtmp_port>/<app_name>` (when
`rtmp_enabled`) and `rtmps://<public_domain>:<rtmps_port>/<app_name>` (when
`rtmps_enabled`). If `public_domain` is empty the frontend should fall back to
`window.location.hostname`.

## Stream Keys

A normal user only sees and manages their own stream keys. An admin sees and
manages all.

`StreamKey`:

```json
{
  "id": 3, "user_id": 1, "username": "admin",
  "app_name": "live", "stream_key": "sk_xxx", "title": "Main stream",
  "is_enabled": true, "created_at": "2026-12-22T10:00:00Z",
  "is_live": true, "relay_count": 2, "enabled_relay_count": 1
}
```

- `GET /api/v1/stream-keys` → `{ "stream_keys": [StreamKey] }`
- `POST /api/v1/stream-keys` — body `{ "app_name"?: string, "stream_key"?: string, "title"?: string, "is_enabled"?: bool, "user_id"?: number (admin only) }`
  - `stream_key` is generated server-side when omitted. → `201 { "stream_key": StreamKey }`
- `PUT /api/v1/stream-keys/{id}` — body any subset of `{ "app_name", "stream_key", "title", "is_enabled" }` → `200 { "stream_key": StreamKey }`. Disabling a key kicks its live stream.
- `DELETE /api/v1/stream-keys/{id}` → `200 { "ok": true }` (kicks live stream, cascades relays).

## Relays

`Relay` (flattened with live runtime state):

```json
{
  "id": 7, "stream_key_id": 3,
  "platform": "youtube", "name": "YouTube Main",
  "rtmp_url": "rtmp://a.rtmp.youtube.com/live2",
  "stream_secret": "••••••••abcd",
  "is_enabled": true, "created_at": "2026-12-22T10:00:00Z",
  "state": "connected",
  "dropped_frames": 0, "reconnect_count": 1, "last_error": "",
  "bytes_sent": 123456, "bitrate_kbps": 5980.5, "queue_len": 0
}
```

- `platform`: one of `douyin`, `bilibili`, `youtube`, `twitch`, `custom`.
- `rtmp_url`: must start with `rtmp://` or `rtmps://`. Unless the server is
  started with `RELAY_ALLOW_PRIVATE_NETWORKS=true`, loopback/private/link-local
  hosts are rejected with `400` on create/update and again after DNS resolution
  at dial time (`last_error` reports the refusal).
- `stream_secret` is **masked** (last 4 characters visible) in every list /
  create / update / toggle response. The full value is only returned by
  `GET /api/v1/relays/{id}/secret`.
- `state`: `connected` | `connecting` | `reconnecting` | `error` | `disabled` | `offline`.
  `offline` = enabled target but stream is not live; `disabled` = `is_enabled == false`.

Endpoints (ownership enforced: owner or admin):

- `GET /api/v1/stream-keys/{id}/relays` → `{ "relays": [Relay] }`
- `GET /api/v1/relays/{id}/secret` → `{ "id": 7, "stream_secret": "<full secret>" }`
- `POST /api/v1/stream-keys/{id}/relays` — body `{ "platform", "name", "rtmp_url", "stream_secret", "is_enabled"?: bool }` → `201 { "relay": Relay }`
- `PUT /api/v1/relays/{id}` — body any subset of `{ "platform", "name", "rtmp_url", "stream_secret", "is_enabled" }`. An omitted or empty `stream_secret` keeps the existing secret (edit forms leave it blank to mean "unchanged"). → `200 { "relay": Relay }`
- `DELETE /api/v1/relays/{id}` → `200 { "ok": true }`
- `POST /api/v1/relays/{id}/toggle` — body optional `{ "enabled"?: bool }`; omitted toggles. Works during a live stream (hot switch). → `200 { "relay": Relay }`
- `POST /api/v1/relays/{id}/restart` — force reconnect. → `200 { "ok": true, "restarted": true|false }` (`false` when stream offline / target disabled).

## Active Streams

`Stream`:

```json
{
  "id": 12, "stream_key_id": 3, "app": "live", "stream_key": "sk_xxx",
  "title": "Main stream", "username": "admin", "user_id": 1,
  "remote_addr": "203.0.113.5:51422",
  "started_at": "2026-12-22T10:00:00Z", "uptime_seconds": 321,
  "bitrate_kbps": 6012.4, "fps": 59.9, "viewers": 1,
  "video_codec": "H.264", "audio_codec": "AAC", "width": 1920, "height": 1080,
  "bytes_in": 12345678,
  "relays": [Relay]
}
```

`video_codec` is `"H.264"`, `"H.265"`, `"AV1"`, `"VP9"` or `""`; `audio_codec` is
`"AAC"`, `"MP3"`, `"Opus"` or `""`;
`width` / `height` are `0` until known. `viewers` = HTTP-FLV preview clients.
`relays` lists **all** relay targets configured for the stream's key, with
runtime state merged in.

- `GET /api/v1/streams` → `{ "streams": [Stream] }` (admin: all; user: own only)
- `DELETE /api/v1/streams/{id}` → `200 { "ok": true }` — kick the publisher (closes RTMP connection and all relays).

## Users (admin only; non-admin → `403`)

- `GET /api/v1/users` → `{ "users": [User] }`
- `POST /api/v1/users` — body `{ "username", "password", "role"?: "user"|"admin" }` → `201 { "user": User }`
  - username: 3–32 chars `[A-Za-z0-9_.-]`; password: min 8 chars.
- `PUT /api/v1/users/{id}` — body any subset of `{ "username", "password", "role", "is_active" }` → `200 { "user": User }`.
  - Deactivating (`is_active: false`) immediately kicks all live streams owned by that user and stops their relays.
- `DELETE /api/v1/users/{id}` → `200 { "ok": true }` (kicks streams, cascades keys/relays).

## WebSocket

`GET /api/v1/ws` — auth via cookie or `?token=<jwt>`. The server pushes one JSON
text frame immediately on connect and then every second:

```json
{
  "type": "stats",
  "timestamp": "2026-12-22T10:00:00Z",
  "inbound_bps": 6123456,
  "outbound_bps": 12246912,
  "streams": [ Stream ]
}
```

- `inbound_bps` = sum of active streams' inbound bitrate (bits/sec).
- `outbound_bps` = sum of relay worker bitrates across active streams.
- `streams` uses the same `Stream` shape as `GET /streams` (including `relays`
  with `state`, `dropped_frames`, `reconnect_count`, `last_error`,
  `bitrate_kbps`, `bytes_sent`, `queue_len`).
- For a non-admin connection, only that user's streams are included and the
  totals are computed over those streams. Reconnect with backoff when the socket
  closes; show a "reconnecting" indicator in the UI.

## HTTP-FLV Preview

- `GET /live/{app}/{stream_key}.flv` — requires the login cookie or `?token=<jwt>`.
  Returns `video/x-flv` with chunked transfer. Use with
  [mpegts.js](https://github.com/xqq/mpegts.js):
  `mpegts.createPlayer({ type: "flv", isLive: true, url }, { enableWorker: true, liveBufferLatencyChasing: true })`.
  - `401` not logged in, `404` stream not live.
  - `stream_key` may contain URL-safe characters; always `encodeURIComponent`
    each path segment. Cookie is sent automatically for same-origin requests.

## Static WebUI

All non-`/api`, non-`/live` paths serve the embedded Svelte SPA; unknown paths
fall back to `index.html` (client-side routing).
