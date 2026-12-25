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

## Passkeys (WebAuthn)

Passkeys let a signed-in user register a discoverable WebAuthn credential
(platform passkey such as Touch ID / Windows Hello / Android, or a security
key) and later sign in with it instead of a password. All POST endpoints below
require `Content-Type: application/json` from the same origin (same CSRF guard
as login; cross-origin / non-JSON → `403`).

The relying party ID is the hostname of `PUBLIC_DOMAIN` (the public origin is
`https://<PUBLIC_DOMAIN>`) when `PUBLIC_DOMAIN` is configured; otherwise it is
derived from the request `Host` and scheme (local dev: open
`http://localhost:8080` — browsers refuse WebAuthn on non-localhost HTTP and
IP-address RP IDs are not supported). WebAuthn also requires a secure context
(HTTPS or localhost).

`Passkey` (never contains key material):

```json
{
  "id": 1,
  "name": "MacBook Touch ID",
  "created_at": "2026-12-22T10:00:00Z",
  "last_used_at": null,
  "backup_eligible": true,
  "backup_state": true,
  "transports": ["internal", "hybrid"],
  "attachment": "platform"
}
```

`last_used_at` is `null` until the passkey has been used to sign in.
`backup_eligible` / `backup_state` mirror the WebAuthn BE/BS flags (a synced
passkey has `backup_state: true`). `transports` is `[]` when the browser did
not report any. `attachment` is `"platform"`, `"cross-platform"` or `""`.

### Ceremony helpers (shared by the endpoints below)

- Begin responses embed the standard WebAuthn JSON options verbatim:
  - registration: `{ "session_id": "...", "publicKey": { "rp": { "id", "name" }, "user": { "id", "name", "displayName" }, "challenge", "pubKeyCredParams", "timeout", "excludeCredentials", "authenticatorSelection", "extensions", ... } }`
  - login: `{ "session_id": "...", "publicKey": { "challenge", "timeout", "rpId", "allowCredentials"?, "userVerification" } }`
- `challenge`, `user.id`, `excludeCredentials[].id` and `allowCredentials[].id`
  are **base64url without padding** strings; the browser must decode them to
  `ArrayBuffer` before calling `navigator.credentials.create()/get()`.
- `session_id` is an opaque server-side ceremony handle (single-use, expires
  after about 2 minutes, bound to the user for registration). It is passed back
  unchanged to the matching `finish` call.
- `credential` in every `finish` request is the browser's `PublicKeyCredential`
  serialized as JSON with base64url fields:
  - registration: `{ "id", "rawId", "type": "public-key", "response": { "clientDataJSON", "attestationObject", "transports"? }, "clientExtensionResults"?, "authenticatorAttachment"? }`
  - login: `{ "id", "rawId", "type": "public-key", "response": { "clientDataJSON", "authenticatorData", "signature", "userHandle"? }, "clientExtensionResults"? }`

### Login (unauthenticated)

- `POST /api/v1/auth/passkey/login/begin` — request `{ "username"?: string }`.
  With a `username` that has passkeys the options list them in
  `allowCredentials`; otherwise (omitted, unknown user, or no passkeys) the
  options are for a discoverable login (`allowCredentials` omitted/empty) so
  the browser shows its passkey chooser.
  - `200` → `{ "session_id", "publicKey": PublicKeyCredentialRequestOptions }`
  - `400` invalid body / host; `429` rate limited (`Retry-After`).
- `POST /api/v1/auth/passkey/login/finish` — request `{ "session_id", "credential" }`.
  - `200` → `{ "token": "<jwt>", "user": User }` and sets the same session
    cookie as password login.
  - `401` passkey verification failed (unknown/foreign credential, bad
    signature, wrong challenge/origin, expired or reused session — all
    indistinguishable); `403` account disabled; `429` rate limited
    (`Retry-After`, failures are counted per client IP like password login).
  - Successful logins update the passkey's `last_used_at` and signature
    counter; backup-state flags are kept in sync.

### Management (any logged-in user; own passkeys only)

- `GET /api/v1/auth/passkeys` → `200 { "passkeys": Passkey[] }` (newest last).
- `POST /api/v1/auth/passkeys/register/begin` — request `{ "password": string }`
  (current account password re-confirmation).
  - `200` → `{ "session_id", "publicKey": PublicKeyCredentialCreationOptions }`.
    The options request a discoverable credential (`residentKey: "required"`),
    exclude the user's existing passkeys for this domain, and request the
    `credProps` extension.
  - `400` invalid body / host; `403` `{ "error": "invalid password" }` (wrong
    password — deliberately not `401` so clients do not treat it as an expired
    session); `409` passkey limit reached (20 per user); `429` rate limited
    (wrong-password attempts count against the same per-IP / per-username
    limiter as login).
- `POST /api/v1/auth/passkeys/register/finish` — request
  `{ "session_id", "name"?: string, "credential" }`. `name` is trimmed and
  limited to 64 characters; empty defaults to `"Passkey"`.
  - `201` → `{ "passkey": Passkey }`; `400` invalid/expired session or
    credential; `409` this credential is already registered or the 20-per-user
    limit was reached (re-checked atomically when saving).
- `DELETE /api/v1/auth/passkeys/{id}` → `200 { "ok": true }`. `404` when the
  passkey does not exist or belongs to another user.

Passwords remain valid after registering passkeys; deleting a passkey only
removes that passkey. Deleting or deactivating a user also invalidates their
passkeys.

## Health check

- `GET /healthz` (unauthenticated) → `200 {"status":"ok"}` (`Content-Type:
  application/json`, `Cache-Control: no-store`). `HEAD /healthz` returns the
  same status without a body; other methods → `405` with `Allow: GET, HEAD`.
  The endpoint is a lightweight liveness probe used by the Docker
  `HEALTHCHECK`; it exposes no configuration, stream or credential state.

## Server info

- `GET /api/v1/server-info` (any logged-in user) →

```json
{ "public_domain": "stream.example.com", "rtmp_enabled": true, "rtmp_port": 1935, "rtmps_enabled": false, "rtmps_port": 1936, "record_enabled": false, "record_cloud_enabled": false, "version": "v1.0.0", "commit": "abc1234", "built_at": "2026-12-23T05:00:00Z" }
```

`version`, `commit` and `built_at` are injected at build time via
`-ldflags "-X main.version=… -X main.commit=… -X main.buildTime=…"` (release
workflow / Docker build args) and are omitted when empty (local `go build`
defaults to `dev`/`unknown`).

OBS server URLs are `rtmp://<public_domain>:<rtmp_port>/<app_name>` (when
`rtmp_enabled`) and `rtmps://<public_domain>:<rtmps_port>/<app_name>` (when
`rtmps_enabled`). When `RTMPS_PUBLIC_HOST` / `RTMPS_PUBLIC_PORT` are
configured (for example an SNI-routed proxy exposing RTMPS on port 443), the
response also includes `rtmps_public_host` and `rtmps_public_port`; the
frontend then shows `rtmps://<rtmps_public_host>:<rtmps_public_port>/<app_name>`
and falls back to `public_domain` / `rtmps_port` for any omitted field. Both
flags report the **live listener state**:
`rtmp_enabled` is `false` when plaintext RTMP is auto-disabled because
`RTMPS_ENABLED=true` (unless `RTMP_ALLOW_PLAINTEXT=true`), and `rtmps_enabled`
may start as `false` and flip to `true` once the certificate files appear
(the server retries every 15 s; the WebUI polls `server-info` while no ingest
listener is active). If `public_domain` is empty the frontend should fall back
to `window.location.hostname`.

`record_enabled` is the global DVR master switch (`RECORD_ENABLED`, default
`false`). When it is `false`, nothing is recorded regardless of per-key
settings; when `true`, each stream key with `record_enabled: true` is written
to a local FLV file while live.

`record_cloud_enabled` is `true` when cloud recording upload is active
(`RECORD_ENABLED=true`, `RECORD_CLOUD_ENABLED=true` and a valid
`RECORD_CLOUD_REMOTE`). While it is `true` the response also includes
`record_cloud_keep_local` (present and `true` only when `RECORD_CLOUD_KEEP_LOCAL=true`;
omitted/false means the local file is deleted after a successful upload) and
`record_cloud_max_attempts` (configured attempts per file), plus
`record_cloud_remote` (the configured rclone destination base) **for admins
only**. Normal users never receive `record_cloud_remote`; they still receive
the other non-secret fields so the Recordings page can show its status. When
cloud recording is inactive all four cloud fields are omitted except
`record_cloud_enabled: false`.

## Stream Keys

A normal user only sees and manages their own stream keys. An admin sees and
manages all.

`StreamKey`:

```json
{
  "id": 3, "user_id": 1, "username": "admin",
  "app_name": "live", "stream_key": "sk_xxx", "title": "Main stream",
  "is_enabled": true, "record_enabled": true, "created_at": "2026-12-22T10:00:00Z",
  "is_live": true, "relay_count": 2, "enabled_relay_count": 1,
  "broadcast_plan": { "pending_overrides": 1, "live_overrides": 0, "revertible_defaults": 2 }
}
```

`record_enabled` is the per-key DVR backup recording toggle (default `true`). It
only takes effect while the server's global `record_enabled` master switch is
on. Toggling it on a live stream starts or stops (finalizes) its recording
immediately.

`broadcast_plan` summarizes the stream key's current broadcast setup (the
temporary switches and remembered defaults created by the broadcast plan
endpoint below); it is always present, with zero counts when nothing is set:

- `pending_overrides`: scheduled next-broadcast overrides stored for the key
  (`stream_key_relay_plans` rows; see `pending_override` on per-key views).
- `live_overrides`: temporary overrides set on the key's current live session
  (`live_override` on per-key views; `0` when the key is offline).
- `revertible_defaults`: persistent per-key switches that cancelling the
  broadcast setup (`DELETE /api/v1/stream-keys/{id}/broadcast-plan`) would now
  restore to their previous values — defaults changed by a broadcast-plan apply
  with `remember_default: true` whose current value still equals the value that
  apply set.

- `GET /api/v1/stream-keys` → `{ "stream_keys": [StreamKey] }`
- `POST /api/v1/stream-keys` — body `{ "app_name"?: string, "stream_key"?: string, "title"?: string, "is_enabled"?: bool, "record_enabled"?: bool, "user_id"?: number (admin only) }`
  - `stream_key` is generated server-side when omitted. → `201 { "stream_key": StreamKey }`
- `PUT /api/v1/stream-keys/{id}` — body any subset of `{ "app_name", "stream_key", "title", "is_enabled", "record_enabled" }` → `200 { "stream_key": StreamKey }`. Changing `stream_key` / `app_name` or disabling a live key kicks its live stream (changing `stream_key` also invalidates the old OBS ingest URL until OBS is updated). `stream_key` is limited to `[A-Za-z0-9_.-]{4,64}`; generated keys are `sk_` + 24 lowercase hex characters.
- `DELETE /api/v1/stream-keys/{id}` → `200 { "ok": true }` (kicks live stream and removes the key's relay bindings; shared relay targets themselves are kept in the owner's library).

## Relays

Relay targets are **shared per owner**: each target belongs to a user and lives
in that user's library, and can be bound to any number of stream keys (a
many-to-many binding, `stream_key_relays`). Binding the same target to several
keys means each bound key pushes to that target when it goes live (useful for
alternate OBS keys for the same platforms). A target's config and secret are
shared by all bound keys. Non-admins see targets they own plus any target bound
to one of their stream keys (a foreign target is read-only except that the key
owner may remove their own keys' bindings); non-admin owners can manage their
own targets and bind them to their own keys; admins see and manage all targets
and bindings.

**One live publisher per target.** A shared target runs at most one outbound
publish connection at a time, so two bound stream keys that go live together
never fight over the same platform stream (the platform would otherwise kick
one ingest or mix both). Election order:

1. the target's **candidate stream key** (`preferred_stream_key_id`) whenever
   that key is live and eligible (target enabled with a secret and its effective
   per-key switch on — see below);
2. otherwise the key that owned the target and stopped within the last 15
   seconds, when it is live and eligible again (its replacement publish
   reconnected after the old session was torn down first);
3. otherwise the current owner if it is still live and eligible (ownership is
   sticky across target edits and replacement publishes of the same key);
4. otherwise the earliest-started live bound key ("first live wins").

Every other live bound key that is eligible stays in state `standby` without
opening a connection; a live bound key whose effective per-key switch is off
reports `disabled` instead and is not part of the election. When the owner
stops, becomes ineligible (target disabled, secret cleared, key unbound,
persistent per-key switch off or live override off), or enters grace and the
grace period expires, the next eligible key is promoted automatically, and the
promoted worker only connects after the previous owner's outbound connection
has been closed. An enabled one-time target waiting for a secret is not
eligible, so nothing is elected until the secret is supplied. Selecting or
clearing the candidate via `PUT /api/v1/relays/{id}/candidate` hot-switches a
live target immediately when the candidate is live and eligible (old worker
stops, new worker connects) without interrupting ingest; a live candidate that
is switched off does not take over until it becomes eligible, and clearing the
candidate keeps the current owner until it ends. Unbinding or deleting the
candidate key clears the stored candidate. The candidate preference is separate
from the runtime owner. Edits that change a shared target for several live keys
(toggle, update, delete, bindings, candidate, config import) are applied to
every affected session in one election pass, so a key is never elected against
another live key's stale view of the target.

**Relay switches: global, persistent per-key, and temporary per-broadcast.**
`is_enabled` on the target is the **global master switch**: when off, no bound
key relays to it (it reports `disabled`). Each binding additionally has a
**persistent per-key switch** (`stream_key_relays.is_enabled`, exposed as
`bindings[].is_enabled` and, on per-key views, `binding_enabled`): turning it
off stops that stream key from relaying to the target by default while other
bound keys keep relaying. On top of the persistent default a broadcast can
carry a **temporary override** that supersedes the persistent per-key switch in
either direction without changing it:

- `live_override` (**while the key is live**): an in-memory switch on the live
  relay session, set/cleared via `PUT /api/v1/stream-keys/{id}/relays/{relayID}/live`
  or in bulk via the broadcast plan endpoint below. It applies immediately,
  is carried over to a replacement publish of the same key, and disappears when
  the broadcast ends (the next broadcast follows the persistent switch again)
  or when the binding is removed.
- `pending_override` (**while the key is offline**): a stored scheduled switch
  (`stream_key_relay_plans`, schema v11) set via the broadcast plan endpoint
  below. It applies to exactly one upcoming broadcast: the ingest lifecycle
  reads the plan atomically when a publish starts, merges it into the new
  session's overrides before the first election (so the target never connects
  against the plan), and deletes the key's plan rows once the broadcast has
  started (if loading the plan or the target list fails transiently, the rows
  are kept for the next broadcast instead of being discarded). A live override
  carried over from a replacement publish wins over a
  scheduled plan for the same target. Plan rows are removed automatically when
  the binding is removed (unbind, binding-set update, target deletion, key or
  target deletion) and when the persistent default is switched to the value a
  plan row already forces.

A broadcast setup can be cancelled in one action with
`DELETE /api/v1/stream-keys/{id}/broadcast-plan` (see the endpoint list below):
it clears every pending plan row and live override of the key and reverts the
persistent defaults that the last apply changed through `remember_default` when
they are still unchanged. The revertible defaults are recorded per binding in
`stream_key_relay_plan_undo` (schema v12) whenever an apply actually changes a
persistent default; a manual default change (`PUT
/api/v1/relays/{id}/stream-keys/{keyID}` that actually changes the stored value —
an idempotent request writing the same value keeps the record), a new apply that
changes the default again, a binding removal or a cancel replaces/consumes that
record. A failed config import restores the record it consumed while rolling back
the binding switch.

Broadcast plan requests (`PUT /api/v1/stream-keys/{id}/broadcast-plan`) are
normalized so an override only exists when it differs from the persistent
default: a choice that equals the resulting default clears any existing live
override or pending plan row instead of keeping a redundant one, and switching
the persistent default to the value a pending plan already forces removes that
redundant row. (The standalone live endpoint stores its value as requested; a
live override equal to the default is simply redundant.) A persisted
per-key switch that is off therefore still lets a broadcast opt in temporarily,
and a persisted on switch can be muted for a single broadcast. The global
master switch always wins over both. A key is eligible to publish to a target
only when the target is globally enabled, has a secret and its effective
per-key switch (live override if set, else the persistent binding switch while
live; pending override if set, else the persistent binding switch while
offline) is on; candidate, reclaim, sticky-owner and first-live rules then
choose the single owner among eligible live keys, and the other eligible live
keys are `standby`. Switching a key off (persistently or via its live override)
while it owns the target promotes the next eligible key immediately.

`Relay` (flattened with live runtime state):

```json
{
  "id": 7, "user_id": 1, "bound_stream_key_ids": [1, 2],
  "bindings": [{ "stream_key_id": 1, "is_enabled": true }, { "stream_key_id": 2, "is_enabled": false }],
  "active_stream_key_id": 1, "preferred_stream_key_id": 2,
  "binding_enabled": true, "live_override": false,
  "platform": "youtube", "name": "YouTube Main",
  "rtmp_url": "rtmp://a.rtmp.youtube.com/live2",
  "stream_secret": "••••••••abcd",
  "is_enabled": true, "is_one_time": false, "created_at": "2026-12-22T10:00:00Z",
  "state": "connected",
  "dropped_frames": 0, "reconnect_count": 1, "last_error": "",
  "last_error_class": "", "retry_exhausted": false,
  "bytes_sent": 123456, "bitrate_kbps": 5980.5, "queue_len": 0
}
```

- `platform`: one of `douyin`, `bilibili`, `youtube`, `twitch`, `facebook`, `custom`.
- `rtmp_url`: must start with `rtmp://` or `rtmps://`. Unless the server is
  started with `RELAY_ALLOW_PRIVATE_NETWORKS=true`, loopback/private/link-local
  hosts are rejected with `400` on create/update and again after DNS resolution
  at dial time (`last_error` reports the refusal).
- `stream_secret` is **masked** (last 4 characters visible) in every list /
  create / update / toggle response. The full value is only returned by
  `GET /api/v1/relays/{id}/secret`. When the stored secret is empty (a
  one-time target waiting for its next key) the field is `""`.
A live per-key view carries `live_override` only; an offline per-key view with
a scheduled choice carries `pending_override` only (for example
`"binding_enabled": true, "pending_override": false, "state": "disabled"`). The
two fields are mutually exclusive and never appear together.

- `bound_stream_key_ids`: ids of every stream key the target is currently bound
  to, sorted ascending (`[]` when bound to none; the library can contain
  unbound targets after unbinding them from all keys).
- `bindings`: the same bindings with each one's persistent per-key switch
  (`{ "stream_key_id", "is_enabled" }`, sorted by key id).
- `binding_enabled`: **per-key views only** — the persistent per-key switch
  for the stream key the view is built for (`bindings[].is_enabled`). Omitted
  on target-level views.
- `live_override`: **per-key views only** — the temporary per-broadcast switch
  set on that key's live session (`true` forced on, `false` forced off).
  Omitted when no override is set (follow the persistent per-key switch).
- `pending_override`: **offline per-key views only** — the scheduled
  next-broadcast switch stored for that key (`true` forced on, `false` forced
  off). Omitted when nothing is scheduled, and on live views (a live key uses
  `live_override`) and target-level views. Present on
  `GET /api/v1/stream-keys/{id}/relays`, `PUT /api/v1/stream-keys/{id}/broadcast-plan`
  and per-key relay responses while the key is offline; on live keys the
  stored plan is not reported because it was already consumed at publish start.
- `revertible_default`: **per-key views only** — `true` when cancelling the
  key's broadcast setup (`DELETE /api/v1/stream-keys/{id}/broadcast-plan`)
  would right now restore this target's persistent per-key switch to a
  remembered value (the same revertibility rule as `revertible_defaults` on the
  stream key summary). Omitted when there is no revertible remembered default.
  Reported on live and offline per-key views alike.
- `restore_default_to`: **per-key views only, alongside `revertible_default`** —
  the persistent switch value (`true` on / `false` off) that cancelling would
  restore for this target. Omitted when `revertible_default` is absent.
- `active_stream_key_id`: id of the live stream key currently elected to
  publish to this target, or `null` when no bound key is live (or the target is
  disabled / awaiting a one-time secret). Shared targets publish from at most
  one key at a time.
- `preferred_stream_key_id`: the persisted candidate stream key chosen in the
  WebUI, or `null` for automatic election (first live bound key wins). It wins
  whenever that key is live and the target is eligible; when the candidate is
  offline, another live bound key may own the target. Cleared automatically
  when the candidate key is unbound from the target or deleted.
- `state`: `connected` | `connecting` | `reconnecting` | `error` | `disabled` | `offline` | `awaiting_secret` | `standby`.
  `error` means the worker stopped auto-reconnecting and stays in that state
  until it is force-restarted (`POST /api/v1/relays/{id}/restart`) or the
  target is retargeted/toggled.
- `last_error_class`: `""` | `"retryable"` | `"permanent"` — classification of
  `last_error` (empty until the first error). `retryable`: dial/TCP/TLS
  failures, timeouts, DNS errors, EOF, dropped connections. `permanent`:
  invalid target URL, an address refused by the SSRF guard, or an explicit
  platform rejection during the handshake (`NetStream.Publish.BadName`,
  `NetConnection.Connect.Rejected`, a publish/connect `_error`, or an
  `onStatus` error). A permanent error is never retried automatically.
- `retry_exhausted`: `true` when the worker gave up reconnecting (it then has
  `state: "error"` and `last_error_class: "permanent"` for permanent errors, or
  `"retryable"` when `RELAY_MAX_RETRIES` consecutive failed attempts occurred;
  default 10, `0` = unlimited). A failed attempt is either a failed connect or a
  connection that dropped before staying up for 30 seconds, so a platform that
  accepts publish and immediately closes still exhausts retries; a connection
  that stayed up for at least 30 seconds resets the streak and the backoff.
  `last_error` is sanitized and never contains the target's stream secret or
  the normalized stream name/query built from it.
  `offline` = enabled target with no relevant live stream (per-key: the key's
  effective per-key switch — pending override if scheduled, else persistent
  binding — is on and the key is offline; target-level: no bound stream is
  live); `disabled` = the target is globally disabled, or a per-key
  view whose effective per-key switch is off (persistent binding off without a
  live/pending override, or live override off, or pending override off) whether
  or not the key is live, or a
  target-level view of a globally enabled target whose live bound keys are all
  switched off (a live key switched off while another bound key still relays
  the target also reports `disabled`); `awaiting_secret` = enabled one-time
  target whose secret has not been set yet and no worker exists for it (no
  worker is started until a secret is provided; if a worker is somehow still
  running after the stored secret was cleared, its runtime state and counters
  are reported as-is); `connecting` = the key (or, target-level, some live
  bound key) is live and eligible but has no worker runtime yet; `standby` =
  this key is live, eligible and bound to the target, but another live key owns
  it (only one key publishes to a shared target at a time, see above); no
  outbound connection is open and counters are zero. When a worker runtime
  exists its state (`connecting`, `connected`, `reconnecting`, `error`) and
  counters are reported as-is.
  Per-key responses (`GET /stream-keys/{id}/relays`, create/bind on a key, live
  `streams[].relays`, broadcast plan) report `state` for that key's session
  (including `standby` and per-key `disabled`) and carry `binding_enabled` plus
  `live_override` (live key) or `pending_override` (offline key when a plan is
  scheduled), and the optional `revertible_default` / `restore_default_to` pair
  when cancelling the key's broadcast setup would revert this target's
  persistent switch. Target-level responses (`GET /relays`, update, toggle,
  candidate, binding switch) merge the runtime from the active owner key,
  falling back to the first live bound key's non-standby, non-disabled runtime,
  then to `connecting` / `disabled` for live bound keys, and finally to
  `offline` / `disabled` / `awaiting_secret` when no bound key is live.
- `is_one_time`: one-time stream mode for platforms that issue a new stream key
  per broadcast (e.g. Facebook Live). For a one-time target `stream_secret` may
  be omitted/empty on create; the target stays `awaiting_secret` until a secret
  is set. Because the target is shared, all bound keys use the same secret: when
  a broadcast on a bound key ends, the secret used for that broadcast is cleared
  automatically **unless another bound stream key is still live** — the cleared
  check runs when the last live bound key's broadcast ends (a new secret set
  during the stream while an older one was already in use is kept for the next
  broadcast). Setting a secret on a live bound stream starts the relay
  immediately (hot switch). Switching `is_one_time` off requires a non-empty
  secret. Update/toggle requests never rewrite an existing secret unless a
  non-empty `stream_secret` is supplied, so a rename/toggle cannot restore a
  secret that was just cleared. Deleting a user also removes their owned targets
  and stops live relay workers on any other user's stream keys bound to them.

Endpoints (ownership enforced: owner or admin; non-owned targets/keys → `404` unless noted):

- `GET /api/v1/relays` → `{ "relays": [Relay] }` — every visible target in target-id order (admin: all targets; non-admin: targets they own plus targets bound to one of their stream keys).
- `POST /api/v1/relays` — body `{ "platform", "name", "rtmp_url", "stream_secret", "is_enabled"?: bool, "is_one_time"?: bool, "stream_key_ids"?: number[], "user_id"?: number }` (`stream_secret` may be empty only when `is_one_time` is `true`). Creates a standalone shared target without a stream key context and optionally binds it to `stream_key_ids` (default `[]`). `user_id` is admin-only (owner of the new target; defaults to caller; non-admin sending another user id → `403`). Non-admin `stream_key_ids` must be caller's own keys. Unknown/foreign key → `404`, unknown owner → `404`. Newly bound live keys are synced immediately. → `201 { "relay": Relay }`
- `PUT /api/v1/relays/{id}/stream-keys` — body `{ "stream_key_ids": number[] }` (required) — sets which stream keys this target applies to in one atomic update and hot-syncs every changed live key (starts/stops relays on added/removed keys). Newly added bindings start with their per-key switch enabled; existing bindings keep their stored switch state. Semantics:
  - admin: `stream_key_ids` is the complete desired binding set (any existing keys may be added or removed);
  - non-admin owner: `stream_key_ids` selects among the caller's own stream keys; bindings on other users' keys (e.g. added by an admin) are preserved; any other key id → `404`;
  - non-admin non-owner (target is bound to one of the caller's keys): may only remove bindings on caller-owned keys (`stream_key_ids` must be a subset of the caller's currently bound keys). Trying to add a key → `403`; a key not owned by the caller → `404`; a target not visible → `404`.
  - → `200 { "relay": Relay }` (target-level state).
- `GET /api/v1/stream-keys/{id}/relays` → `{ "relays": [Relay] }` — targets bound to this stream key, in target-id order.
- `POST /api/v1/stream-keys/{id}/relays` — body `{ "platform", "name", "rtmp_url", "stream_secret", "is_enabled"?: bool, "is_one_time"?: bool }` (`stream_secret` may be empty only when `is_one_time` is `true`) → creates a new target owned by the key's owner and binds it to this key → `201 { "relay": Relay }` (lower-level alternative to `POST /relays`).
- `PUT /api/v1/stream-keys/{id}/relays/{relayID}` — bind an existing shared target to this stream key (idempotent; non-admin: target must be caller's own). Applies immediately to a live stream. → `200 { "relay": Relay }` (per-key state).
- `DELETE /api/v1/stream-keys/{id}/relays/{relayID}` — unbind a target from this key only (the target stays in the library and on its other keys; stops this key's live relay immediately) → `200 { "ok": true }`. Allowed for the key's owner or an admin.
- `GET /api/v1/relays/{id}/secret` → `{ "id": 7, "stream_secret": "<full secret>" }`
- `PUT /api/v1/relays/{id}` — body any subset of `{ "platform", "name", "rtmp_url", "stream_secret", "is_enabled", "is_one_time" }`; edits the shared target and hot-applies to every live bound stream. An omitted or empty `stream_secret` keeps the existing secret (edit forms leave it blank to mean "unchanged"); on a one-time target that is how a freshly cleared target is left waiting, and sending a non-empty `stream_secret` sets the key for the next broadcast. → `200 { "relay": Relay }`
- `DELETE /api/v1/relays/{id}` → deletes the shared target from the library and unbinds it from every stream key (stops live relays on all bound keys) → `200 { "ok": true }`
- `POST /api/v1/relays/{id}/toggle` — body optional `{ "enabled"?: bool }`; omitted toggles. This is the target's **global master switch**: it enables/disables the target for every bound key (hot switch; workers stop/start on all live bound keys). For a single key use the binding switch or live override endpoints below. → `200 { "relay": Relay }`
- `PUT /api/v1/relays/{id}/stream-keys/{keyID}` — body `{ "enabled": bool }` (required); sets the **persistent per-key switch** of an existing binding without changing the target's global switch or other bindings. Caller must own the target and, for non-admins, the stream key (`404` otherwise; admins may toggle any bound key); unbound pair → `404`; invalid ids, malformed JSON, unknown fields or missing `enabled` → `400`; global-disabled targets stay disabled regardless. Hot-applies to every live bound key in one election pass (switching the owner off promotes a standby key, switching a standby key off just removes it from standby). Audited as `relay.binding_toggle` with `detail: { bound_key_id, enabled }`. → `200 { "relay": Relay }` (target-level state).
- `PUT /api/v1/stream-keys/{id}/relays/{relayID}/live` — body `{ "enabled": bool | null }`; empty body, `{}`, an omitted field or `null` clears the override, `true`/`false` forces the target on/off for this broadcast only. Sets/clears the **temporary per-broadcast override** of the key's live session: it supersedes the persistent per-key switch in either direction without changing it, is carried over to a replacement publish of the same key, and disappears when the broadcast ends (the next broadcast follows the persistent switch) or when the binding is removed (unbind, binding-set update, target deletion). The target's global switch always wins while off. Caller must own both the stream key and the target, or be an admin (`404` otherwise); invalid ids, malformed JSON or unknown fields → `400`; unbound key → `404`; key not live → `409`. Applies immediately (switching the owner off promotes the next eligible live key; switching the candidate on preempts the owner). Audited as `relay.live_toggle` with `detail: { bound_key_id, enabled }` (`enabled` is `null` when cleared). → `200 { "relay": Relay }` (per-key state, including `binding_enabled`/`live_override`).
- `PUT /api/v1/stream-keys/{id}/broadcast-plan` — one request used by the WebUI "建立本次直播" setup wizard to apply the per-target decisions for one stream key. Body `{ "targets": [{ "relay_id": number, "enabled": bool, "remember_default"?: bool }, ...] }` (`targets` required, may be `[]` → no-op success, max 100 entries, no duplicate `relay_id`, `enabled` required per entry, `remember_default` defaults to `false`; unknown fields → `400`). For each listed target the server first updates the persistent per-key switch when `remember_default` is `true`; the requested `enabled` value then becomes a **temporary override only when it differs from the resulting persistent default** (an equal value clears any existing override/pending row instead). When the key is **live** the choice is applied immediately as live overrides for the current broadcast and the shared-target election runs once (hot failover/promotion happens in the same pass); the temporary overrides are not written to `stream_key_relay_plans`, while any `remember_default: true` decisions still update the persistent per-key switches immediately (and clear redundant plan rows). If the broadcast ends between the liveness check and applying the live overrides, the temporary choices are stored as an offline plan for the next broadcast instead and the response reports `live: false` (the fallback write uses a non-cancellable context so a client disconnect cannot lose it). If instead the live session still exists but holds a stale target list (so installing the overrides fails for a target it has not loaded yet), the server reloads the target list and installs the list and overrides together, keeping `live: true`; only when no live session remains does it fall back to the offline plan, and if the targets cannot be reloaded or a still-live session cannot adopt the switches the request returns `500` without modifying the live session (the caller can retry). Whenever the request ends up offline, temporary switches parked for a replacement publish (no session attached) are cleared for the listed targets so they cannot win over the freshly stored plan when the next broadcast starts; a relay session still attached after its hub stream left (a broadcast that is ending) is neither mutated nor reconciled, since its teardown discards its switches and syncing it could start workers for an ended broadcast. When the key is **offline** the overrides are stored in `stream_key_relay_plans` for the next broadcast only and consumed/cleared when that broadcast starts (see the switch section above). Targets not listed are left untouched (e.g. globally disabled or other-owner targets are excluded by the WebUI and keep their stored state). Caller must own the stream key and each listed target, or be an admin (`404` otherwise); unknown key/target → `404`; a target not currently bound to the key → `404`; invalid body/id/duplicate/limit → `400`; storage errors → `500`. Audited as `stream_key.broadcast_plan` (target: the stream key id/title) with `detail: { live, defaults_updated, overrides, targets_total, targets: [{ relay_id, enabled, default, remember_default }], targets_truncated? }` — `targets` lists at most the first 32 entries (`targets_total` is the full number of listed targets and `targets_truncated` is `true` when more than 32 were listed); never the relay URL or secret. → `200 { "stream_key_id": number, "live": bool, "broadcast_plan": { "pending_overrides": number, "live_overrides": number, "revertible_defaults": number }, "relays": [Relay] }` (`relays` are per-key views: `pending_override` when offline and scheduled, `live_override` when live and overridden, `revertible_default`/`restore_default_to` where applicable, plus the updated `binding_enabled`/`state`; `broadcast_plan` is the key's summary after the apply, identical in shape to the stream key summary).
- `DELETE /api/v1/stream-keys/{id}/broadcast-plan` — **cancels the stream key's broadcast setup** (the counterpart of the `PUT` below; used by the WebUI to cancel a previously created setup in one action instead of rebuilding it by hand). Clears every temporary override of the key — all scheduled next-broadcast overrides (`stream_key_relay_plans` rows) and, when the key is live, every temporary override of the current broadcast session (including overrides carried over to a replacement publish) — and reverts persistent per-key switches changed by an earlier broadcast-plan apply with `remember_default: true` back to their previous values. A persistent switch is restored only when its current value still equals the value that apply set (a later manual default change is kept, never overwritten). The target's global master switch, bindings, secrets and other keys are never touched. Clears the revertible-default record for the key as it applies the restore. When the key is live the result hot-applies in one election pass (removing a forced-on override stops the relay or promotes the next eligible live key; removing a forced-off override on a default-on binding starts the relay). If the broadcast ends before the live overrides are cleared, they disappear with the session and the response reports `live: false`. Only a broadcast the hub still holds is reconciled; a no-op cancel (zero overrides cleared and zero defaults restored) skips the relay election pass entirely. Idempotent: succeeds with zero counts when there is nothing to cancel. No request body is used (a body, if sent, is ignored). Caller must own the stream key or be an admin (`404` otherwise); invalid id → `400`; storage errors → `500`. Audited as `stream_key.broadcast_plan_cancel` (target: the stream key id/title) with `detail: { live, overrides_cleared, defaults_restored, noop? }` — counts only, never relay URLs or secrets; `noop: true` is present only when the request changed nothing (idempotent repeat). → `200 { "stream_key_id": number, "live": bool, "overrides_cleared": number, "defaults_restored": number, "broadcast_plan": { "pending_overrides": 0, "live_overrides": 0, "revertible_defaults": 0 }, "relays": [Relay] }` (`broadcast_plan` is authoritative zeros after a successful cancel; `relays` are the per-key views after cancellation: no `pending_override`/`live_override`/`revertible_default` remains, `binding_enabled` and `state` reflect the restored persistent defaults).
- `PUT /api/v1/relays/{id}/candidate` — body `{ "stream_key_id": number | null }`; sets the shared target's candidate (preferred) stream key, or clears it with `null` (empty/omitted field also clears). The key must currently be bound to the target (`400` otherwise) and the caller must own the target or be an admin (`404` otherwise). Applies immediately to live streams: if the chosen key is live and eligible (its effective per-key switch on) the publish worker hot-switches to it at once; if it is offline nothing connects and the current owner, if any, is kept; a live but switched-off candidate takes over only once it becomes eligible. Audited as `relay.select_key` with `detail.candidate_key_id` (`0` when cleared). → `200 { "relay": Relay }` (target-level state).
- `POST /api/v1/relays/{id}/restart` — force reconnect the active owner worker of this target (shared targets run one worker at a time; standby keys have no worker to restart) → `200 { "ok": true, "restarted": true|false }` (`false` when no bound key is live / target disabled / one-time target still `awaiting_secret`).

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
  "relays": [Relay],
  "state": "live"
}
```

`remote_addr` is the publisher's TCP source address:port. When the RTMPS
listener runs with `RTMPS_PROXY_PROTOCOL=true` behind a trusted reverse proxy,
it is the source address from the PROXY protocol header (the real client
address and port) instead of the proxy's own address.

`video_codec` is `"H.264"`, `"H.265"`, `"AV1"`, `"VP9"` or `""`; `audio_codec` is
`"AAC"`, `"MP3"`, `"Opus"` or `""`. Enhanced RTMP (FourCC `avc1`, `hvc1`, `hev1`,
`av01`, `vp09`) packets are passed through unchanged; an unsupported FourCC or
legacy FLV codec, or a malformed Enhanced video header, closes the publisher
with an `onStatus` error (`NetStream.Publish.BadMedia`) and a readable
description instead of forwarding the packet;
`width` / `height` are `0` until known. `viewers` = HTTP-FLV preview clients.
`relays` lists **all** shared relay targets bound to the stream's key, with
runtime state merged in (per-key: `standby` when another live key owns the
target, `disabled` when the target is globally off or this key's effective
per-key / live-override switch is off, `binding_enabled` for the persistent
per-key switch, `live_override` when a temporary switch is set (a scheduled
`pending_override` was consumed at publish start and is never shown on a live
stream), `revertible_default` / `restore_default_to` when cancelling the key's
broadcast setup would revert that target's persistent switch,
`active_stream_key_id` naming the owner, `preferred_stream_key_id` the stored
candidate) and `bound_stream_key_ids` / `bindings` showing every key the target
is bound to.

- `state`: `"live"` while a publisher is attached, or `"reconnecting"` when the
  publisher disconnected unexpectedly and the stream is inside the ingest grace
  period (`INGEST_GRACE_PERIOD_SEC`, default 10s, `0` disables). While
  reconnecting the stream stays listed, its subscribers (HTTP-FLV preview) and
  relay workers stay alive, and no `ingest.disconnected` alert is sent yet. A
  publisher that reconnects under the same app/key within the window resumes
  the same stream (same `id`, `remote_addr`/`title`/`username` refreshed from
  the new connection, relayed timestamps continue monotonically, fresh
  metadata/sequence headers are forwarded); if the window expires the stream
  is removed, relays stop, one-time relay secrets are cleared and the alert is
  emitted. Intentional stops (clean publisher unpublish, admin kick, key
  disable/rotation, account deactivation, replacement publish, shutdown) never
  enter the grace state.
- `grace_until`: RFC3339 deadline of the reconnect window; present only while
  `state` is `"reconnecting"`.
- `recording`: local FLV backup recording status; omitted when the stream is
  not being recorded (recording disabled, or the key's `record_enabled` is
  off). While present:

```json
{ "state": "recording", "bytes": 52428800, "started_at": "2026-12-22T10:00:01Z", "filename": "key3_20261222-100001Z_s12_3fa9c2d1.flv" }
```

  - `state`: `"recording"` while writing; `"limit_reached"` when
    `RECORD_MAX_SIZE_MB` / `RECORD_MAX_TOTAL_GB` stopped the recording;
    `"error"` when the file could not be written. A stopped recording stays
    visible (with its last byte count) until the broadcast ends.
  - `filename` is the base name inside `RECORD_DIR`: key row id, UTC segment
    start time, runtime stream id and a short random suffix only — it never
    contains the stream key.
  - When segment rotation is enabled (`RECORD_SEGMENT_MINUTES` /
    `RECORD_SEGMENT_SIZE_MB`) the broadcaster continues recording into a new
    file; `filename` and `bytes` then describe the **current segment** (bytes
    resets when a new segment starts) while `started_at` stays the session
    start. Each rotated segment is a standalone playable FLV (onMetaData,
    audio/video sequence headers, starts at the next video keyframe, timestamps
    rebased to 0).
  - During the ingest grace period the same recording continues across a
    resume; it is finalized when the broadcast ends or the grace window
    expires. Reconnecting FLV preview clients do not affect the recording.
  - Rotated segments that never received a media frame (for example stop right
    after a rotation while waiting for a keyframe) are deleted and do not
    produce an upload row. A recording that stopped in `error` state (or whose
    final close/sync failed) is kept locally for inspection and is not
    uploaded automatically: when cloud upload is active it is recorded as a
    `failed` row with an explanatory `error` (so the startup directory scan
    skips it) and never auto-deleted.

- `GET /api/v1/streams` → `{ "streams": [Stream] }` (admin: all; user: own only)
- `DELETE /api/v1/streams/{id}` → `200 { "ok": true }` — kick the publisher (closes RTMP connection and all relays).

## Recordings (cloud upload)

When `RECORD_CLOUD_ENABLED=true` (requires `RECORD_ENABLED=true` and an rclone
remote in `RECORD_CLOUD_REMOTE`), every finalized local FLV recording — or
every rotated segment when segmentation is enabled — is uploaded with the
external `rclone copyto` CLI in the background. Pending uploads survive
restarts; the local file is deleted only after the upload succeeded and the
`uploaded` state was persisted, unless `RECORD_CLOUD_KEEP_LOCAL=true`. When
cloud upload is enabled and neither `RECORD_SEGMENT_MINUTES` nor
`RECORD_SEGMENT_SIZE_MB` is set, recordings are segmented by default every 10
minutes or 512 MiB (whichever comes first) so local disk usage stays bounded
while the previous segment uploads. `RECORD_MAX_SIZE_MB` caps each segment
when segmentation is active (reaching it rotates instead of stopping), and
stops the recording with `limit_reached` when segmentation is off.

`RecordingUpload` (stream key identity is snapshotted when the recording is
finalized, so history survives stream key deletion):

```json
{
  "id": 12,
  "stream_key_id": 2,
  "stream_key_title": "Main Show",
  "app_name": "live",
  "username": "alice",
  "filename": "key2_20261226-013000Z_s12_3fa9c2d1.flv",
  "size_bytes": 314572800,
  "started_at": "2026-12-26T01:30:00Z",
  "ended_at": "2026-12-26T01:42:17Z",
  "state": "uploaded",
  "remote_path": "gdrive:rtmp-recordings/key2_20261226-013000Z_s12_3fa9c2d1.flv",
  "attempts": 1,
  "uploaded_at": "2026-12-26T01:42:31Z",
  "local_deleted": true,
  "created_at": "2026-12-26T01:42:17Z"
}
```

- `state`: `"pending"` (queued, or waiting for a retry after a failed attempt),
  `"uploading"` (rclone is running), `"uploaded"` (remote copy succeeded) or
  `"failed"` (all configured attempts failed, or the local file is gone). When
  `state` is `"pending"` and `attempts > 0`, `error` holds the last failure and
  a retry is scheduled with exponential backoff.
- `attempts`: number of upload attempts made for the current try (reset to `0`
  by a manual retry); compare with `record_cloud_max_attempts` from
  `server-info`.
- `remote_path`: full rclone destination (`<RECORD_CLOUD_REMOTE>/<filename>`);
  **only present for admins**. It is omitted for normal users. Rows that are
  not `uploaded` yet always upload to the currently configured
  `RECORD_CLOUD_REMOTE`; rows that already reached `uploaded` keep the
  destination they were uploaded to.
- `error`: sanitized, bounded (≤ 500 runes) tail of the last rclone failure;
  omitted when empty. Configured paths, the remote base, credential-looking
  values and URL userinfo are redacted before storage.
- `local_deleted`: `true` once the local recording file has been removed after
  a successful upload (or was already gone). It stays `false` when
  `RECORD_CLOUD_KEEP_LOCAL=true` or when deleting the local file failed. Rows
  uploaded while keep-local was enabled keep their local file even if the
  setting is later switched to `false` (the retention sweeper still expires
  them like any other unprotected recording).
- `uploaded_at`: omitted until the upload succeeds.
- `started_at` / `ended_at`: segment start and finalization time (RFC3339
  UTC). For an untracked pre-existing recording adopted at startup these are
  the file's modification time.

- `GET /api/v1/recordings?limit=50&offset=0&state=` (any logged-in user) →
  `200 { "recordings": [RecordingUpload], "total": number, "limit": number, "offset": number, "counts": { "pending": n, "uploading": n, "uploaded": n, "failed": n } }`
  - Admins see every row and the `remote_path` field. Normal users only see
    rows whose snapshotted `user_id` is their own (including rows whose stream
    key was later deleted), and never receive `remote_path`.
  - `limit` 1–200 (default 50); `offset` ≥ 0 (default 0); `state` optional and
    one of `pending`, `uploading`, `uploaded`, `failed`. Invalid values → 400.
    Unauthenticated → 401.
  - `recordings` is ordered newest first (`id DESC`) and is `[]` (never
    `null`) when empty. `total` counts rows matching the owner and `state`
    filter; `counts` always summarizes all states for the same owner (it is
    not narrowed by `state`).
- `POST /api/v1/recordings/{id}/retry` (owner or admin; no body) re-queues a
  `failed` upload whose local file is still present.
  - Validation order: invalid id → 400; row missing or owned by another user
    (non-admin) → 404 (same body, no existence oracle); cloud recording not
    active → 409 `{ "error": "cloud recording is not enabled" }`; row is not
    in `failed` state → 409 `{ "error": "only failed uploads can be retried" }`
    (the `failed → pending` transition is atomic, so concurrent retries cannot
    start duplicate uploads); local file missing → 409
    `{ "error": "local recording file is missing" }` (row stays failed).
  - Success → `200 { "recording": RecordingUpload }` with `state: "pending"`,
    `attempts: 0`, `error` cleared; `remote_path` is included only for admins.
  - Audited as `recording.upload_retry` (target type `recording`, target id =
    row id, target name = filename; detail: `filename`, `previous_attempts`,
    `state`; never the remote path, error text or stream key).

## Recording settings (admin only; non-admin → `403`)

Admins can view and change recording / cloud upload settings from the WebUI
(`/settings`, 「系統設定」 → 錄影與雲端上傳) without editing the environment
file or restarting. Environment variables provide the defaults; values saved
here are stored as overrides in SQLite (`recording_settings`, row id `1`) and
take precedence over the environment. Changes apply at runtime: the recorder's
enable switch / size caps / retention / segment rotation update immediately
(active recordings follow size and segment changes on the next packet and are
gracefully finalized if recording is disabled), and cloud option changes
replace the upload manager (in-flight rclone is cancelled and the rows resume
with the new settings). `server-info`'s `record_enabled`,
`record_cloud_enabled`, `record_cloud_keep_local`, `record_cloud_max_attempts`
and (admin-only) `record_cloud_remote` reflect the live values.

`RecordingSettings`:

```json
{
  "enabled": true,
  "max_size_mb": 0,
  "max_total_gb": 4,
  "retention_days": 7,
  "segment_minutes": 10,
  "segment_size_mb": 512,
  "cloud_enabled": true,
  "cloud_remote": "gdrive:rtmp-recordings",
  "rclone_bin": "rclone",
  "rclone_config": "/var/lib/rtmp-relay/rclone/rclone.conf",
  "keep_local": false,
  "concurrency": 1,
  "max_attempts": 5,
  "bwlimit": ""
}
```

- `enabled`: DVR recording master switch (`RECORD_ENABLED`). `cloud_enabled`
  requires `enabled` and a valid `cloud_remote`; saving `cloud_enabled: true`
  while `enabled` is false → 400 `cloud upload requires recording to be enabled`.
  When cloud upload is only *inherited* from the environment while recording
  is disabled it is inert: resolved views show `cloud_enabled: false` (and no
  automatic cloud segment defaults) with `adjusted: true`.
- Segment defaults: when `cloud_enabled` is true and neither
  `segment_minutes` nor `segment_size_mb` was set by environment or override,
  the effective values are 10 minutes / 512 MiB. An explicit `0` (override or
  environment) disables that automatic rotation.
- Ranges: `max_size_mb` 0–1048576, `max_total_gb` 0–1024, `retention_days`
  0–3650, `segment_minutes` 0–1440, `segment_size_mb` 0–1048576, `concurrency`
  1–8, `max_attempts` 1–100; `rclone_bin`/`rclone_config` ≤ 1024 chars and no
  leading `-` or control characters; `bwlimit` ≤ 256 chars (`--bwlimit`
  syntax); `cloud_remote` follows the same rules as `RECORD_CLOUD_REMOTE`
  (named remote or local path, no inline `key=value` parameters, no `..`).
- `rclone_config` is passed to rclone as `--config`; when non-empty it must be
  an absolute path ending in `.conf` without `..` segments or control
  characters (the same rule applies to the environment value; invalid
  environment cloud configuration is sanitized as described below).

`GET /api/v1/recordings/settings` →
`200 { "settings": RecordingSettings, "defaults": RecordingSettings, "overrides": {…only overridden fields…}, "updated_at"?: RFC3339, "status": RecordingSettingsStatus, "adjusted"?: true }`

- `defaults` is the environment-derived effective baseline (same shape as
  `settings`, after the same sanitizing below); `overrides` contains only
  fields saved from the WebUI. A field omitted from `overrides` inherits the
  environment value.
- Resolution rules (shared with startup, so the reported `settings` match what
  the server runs): cloud upload is disabled when recording is disabled; if
  the merged settings are otherwise invalid (invalid stored override values,
  or an invalid environment cloud configuration) the server falls back to
  sanitized environment defaults rather than failing open (local recording is
  kept, invalid cloud fields are cleared) and `adjusted: true` is returned.
  Startup logs a warning when this happens.
- `status`: `{ "rclone_bin", "rclone_available", "rclone_version"?, "rclone_error"?, "rclone_config", "rclone_config_exists", "rclone_config_writable", "record_dir", "recording_active", "cloud_active" }` — probes the configured rclone binary (`rclone version`, ~3 s timeout) and config path permissions; `rclone_error` is sanitized. `rclone_config` is always present (empty string when unset).

`PUT /api/v1/recordings/settings` — body `{ "overrides": { …nullable fields… } }`
(the `overrides` member is required; a missing or `null` member → 400; unknown
fields → 400; an omitted or `null` field inside it removes that override; `{}`
resets everything to the environment defaults). Text fields are trimmed and
`rclone_config` is cleaned before validation, persistence and echo. Concurrent
saves, retries and settings reads are serialized (last save wins atomically);
cross-origin requests are rejected (403).

- Validation → 400 `{ "error": "<field> …" }`; success persists the overrides,
  applies the effective settings at runtime and returns the same body as `GET`
  (200). If applying fails after persisting, the previous overrides are
  restored (with a detached context so a client disconnect cannot skip the
  rollback) and 400 is returned.
- Audited as `recording.settings_update` (target type `recording`, target name
  `recording settings`; detail: `fields` — the sorted names of supplied
  override keys — plus `enabled`, `cloud_enabled`, `max_attempts`,
  `keep_local`; never the remote value or rclone config content).

`POST /api/v1/recordings/settings/test` — no body. Runs `rclone mkdir` against
the saved effective `cloud_remote` (creates the destination directory if
needed) to verify the binary, config and credentials; ~45 s timeout.

- `200 { "ok": true, "message": "destination is reachable" }` or
  `200 { "ok": false, "error": "<sanitized rclone error>" }`; 400
  `cloud remote is not configured` / invalid `cloud_remote`.
- Audited as `recording.settings_test` (detail: `ok`; a failed test is
  recorded with result `failure` even though the HTTP status is 200).

`POST /api/v1/recordings/settings/rclone-config` — body `{ "content": "<rclone.conf text>" }`
(write-only; the content is never returned by any endpoint). Atomically writes
the saved effective `rclone_config` file with mode `0600` (the parent
directory must exist and be writable by the service user; over SSH this is
typically `/var/lib/rtmp-relay/rclone/` owned by `caddy`).

- 400 when `rclone_config` is empty, the path is not absolute / does not end
  with `.conf` / contains `..` or control characters, or the content is empty,
  contains NUL bytes or exceeds 256 KiB; 500 with a sanitized message on write
  failure.
- Success: `200 { "ok": true, "path": "<rclone_config>", "bytes": n }`.
- Audited as `recording.rclone_config_update` (detail: `path`, `bytes`; never
  the content).

### rclone setup wizard (admin only)

Two endpoints back the WebUI rclone setup wizard: they validate a provider
description, render the rclone config section server-side (whitelisted keys
only, never accepting raw config text), optionally test it against the
provider, and merge it into the existing rclone config file while preserving
other sections and comments. Secrets are write-only and never echoed.

Request body (both endpoints):

```json
{
  "provider": "s3compat",
  "remote_name": "s3c",
  "path": "bucket/rtmp-recordings",
  "config_path": "/var/lib/rtmp-relay/rclone/rclone.conf",
  "options": { "endpoint": "https://s3.example.com", "access_key_id": "…", "secret_access_key": "…", "region": "us-east-1" },
  "enable_cloud": true
}
```

- `provider` (required): `gdrive`, `onedrive`, `dropbox`, `s3`, `r2`,
  `s3compat`, `webdav` or `local`. Supported options per provider (unknown
  keys → 400; all values are trimmed, length-limited and must not contain
  control characters):
  - `gdrive`: `token` (required; JSON object printed by
    `rclone authorize "drive"`, pretty-printed JSON is compacted),
    `client_id` + `client_secret` (optional, must be provided together).
    Section: `type = drive`, `scope = drive.file` (non-sensitive scope: the app
    can only create/manage its own files and the folders it creates, such as
    the recording folder; this avoids restricted-scope OAuth verification and
    allows publishing the OAuth app to production with long-lived refresh
    tokens). `path` = optional folder.
  - `onedrive`: `token` (required), `client_id` + `client_secret` (optional
    pair), `drive_type` (`personal` | `business`, optional). `path` = optional
    folder.
  - `dropbox`: `token` (required), `client_id` + `client_secret` (optional
    pair). `path` = optional folder.
  - `s3` (Amazon S3): `access_key_id`, `secret_access_key` (required),
    `region` (default `us-east-1`). Fixed `provider = AWS`, `env_auth = false`.
    `path` = required `bucket` or `bucket/prefix`.
  - `r2` (Cloudflare R2): `access_key_id`, `secret_access_key`, `endpoint`
    (required, `https://<account>.r2.cloudflarestorage.com`). Fixed
    `provider = Cloudflare`, `env_auth = false`. `path` = required
    `bucket[/prefix]`.
  - `s3compat` (MinIO, Wasabi, Backblaze B2 S3, …): `access_key_id`,
    `secret_access_key`, `endpoint` (required http(s) URL), `region`
    (default `us-east-1`), `force_path_style` (`true`/`false`, optional).
    Fixed `provider = Other`, `env_auth = false`. `path` = required
    `bucket[/prefix]`.
  - `webdav` (Nextcloud, OwnCloud, …): `url` (required http(s) URL), `user`,
    `pass` (required; stored obscured using `rclone obscure` — the plaintext
    password is passed to rclone on stdin and never written), `vendor`
    (`nextcloud` | `owncloud` | `sharepoint` | `other`, optional). `path` =
    optional folder.
  - `local`: absolute directory in `path` (required; no `options`, no config
    section is written). `cloud_remote` becomes the directory path itself.
- `remote_name` (required for config-based providers): rclone section name
  (`[name]`; letters, digits and `_-+.@ `, max 64 chars, no comma, no leading
  `-`/space). `path` is trimmed of leading/trailing `/` for remote providers;
  the final destination `name:path` must satisfy the `cloud_remote` rules.
- `config_path` (config-based providers): absolute `.conf` path; defaults to
  the saved effective `rclone_config` (an override is stored when supplied).
  Required (400 `rclone config path is required`) when neither is set.
  Ignored for `local`.
- `enable_cloud` (optional bool, apply endpoint only; tri-state): omitted or
  `null` leaves `cloud_enabled` unchanged; `true` stores `cloud_enabled: true`
  (needs effective `enabled: true`, otherwise 400 `cloud upload requires
  recording to be enabled`); `false` stores `cloud_enabled: false` (turns
  cloud upload off explicitly).

`POST /api/v1/recordings/settings/rclone-remote/test` — builds the section
(or validates the local directory) and runs `rclone mkdir` against the
destination using the configured rclone binary: for config-based providers the
section is written to a private temporary `rclone.conf` (0600, deleted before
returning; WebDAV passwords are obscured through the configured rclone
binary). Nothing is saved.

- `200 { "ok": true, "message": "destination is reachable" }` or
  `200 { "ok": false, "error": "<sanitized rclone error>" }`; malformed or
  invalid provider/options/name/path → 400 `{ "error": "…" }`.
- Audited as `recording.rclone_remote_test` (target type `recording`, target
  name `rclone setup wizard`; detail `provider`, `ok`; a failed test is
  recorded with result `failure`).

`POST /api/v1/recordings/settings/rclone-remote` — applies the wizard
configuration:

1. Validates the provider/options/path and (when needed) `config_path`,
   effective settings and the cloud/recording rule before touching anything.
2. For config-based providers reads the existing config file (≤ 256 KiB),
   replaces the `[remote_name]` section or appends it (other sections,
   comments and formatting are preserved) and writes the result atomically
   with mode 0600. `local` writes no config file.
3. Stores overrides: `cloud_remote = name:path` (or the local directory),
   `rclone_config = config_path` when applicable, and `cloud_enabled` when
   `enable_cloud` is supplied (see above); existing unrelated overrides are
   preserved.
4. Applies the effective settings at runtime; on any failure the previous
   overrides, runtime and config file content are restored.

- `200` with the same body as `GET /api/v1/recordings/settings` (the
  configured remote is visible in `settings.cloud_remote` /
  `settings.rclone_config`; secrets are never returned).
- Audited as `recording.rclone_remote_configure` (target type `recording`,
  target name `rclone remote`; detail: `provider`, `remote_name`,
  `config_updated`, `cloud_enabled`, `enable_cloud` (whether the request
  supplied the flag); never credentials, endpoints or paths).

## Access Log & HTTP Latency (admin only; non-admin → `403`)

The server records every completed HTTP request into an in-memory ring buffer of
the most recent 500 entries (API calls, static WebUI assets, HTTP-FLV viewer
sessions and WebSocket sessions) and writes a compact `access: <method> <path>
<status> <duration> <bytes> ip=… user=…` line to the process log. HTTP-FLV and
WebSocket entries appear when the connection closes, so their `duration_ms`
reflects the whole session. `bytes` counts response-body bytes written through
the `ResponseWriter`: it covers API/asset bodies and HTTP-FLV output, but is `0`
for hijacked WebSocket sessions (frames bypass the recorder). The log resets on
restart.

Before recording, paths are canonicalized (repeated slashes and dot segments
resolved) and every `/live/…` path has its stream key masked: for
`/live/{app}/{key}.flv` the app segment is kept and the key becomes
`••••••••` + last 4 characters for keys longer than 4 characters, or just
`••••••••` for shorter keys; any other `/live/…` shape masks everything after
`/live/`. Query parameter names are compared case-insensitively after
percent-decoding, and `token` / `access_token` values are replaced with `***`
(`?%74oken=…` is redacted too). Control characters (decoded `%0A`, `%1B`, …) are
escaped (`\x0a`, `\x1b`) so fields stay on one log line, and oversized fields
are truncated (path/query 2048 bytes, method 16, ip/user 64). `user` is the
authenticated username, or `""` when the request was anonymous (successful
password / Passkey login and logout record the user).

- `GET /api/v1/access-log?limit=100&kind=api` (admin only)
  - `limit`: 1–500 (default 100; empty value = default). `kind`: `api` | `flv`
    | `ws` | `asset` (omit or leave empty for all). Out-of-range / unknown
    values → `400`.
  - → `200 { "entries": [AccessEntry], "summary": LatencySummary }`, newest
    first; the filter is applied before `limit`.

`AccessEntry`:

```json
{
  "id": 42, "time": "2026-12-22T10:00:00.123Z", "method": "GET",
  "path": "/live/live/••••••••c22.flv", "query": "token=***", "kind": "flv",
  "status": 200, "duration_ms": 60123.45, "bytes": 48123456,
  "ip": "203.0.113.5", "user": "admin"
}
```

`LatencySummary` is a rolling 5-minute aggregation over `kind = "api"` requests
only (HTTP-FLV / WebSocket sessions live much longer than handler latency, and
static assets are excluded). Failed WebSocket handshakes (any non-`101`
response on `/api/v1/ws`) are recorded as `kind = "api"`, so they are counted
in `requests` and `errors_4xx` / `errors_5xx`; `kind = "ws"` entries are
established sessions only.

```json
{
  "window_seconds": 300, "requests": 12, "errors_4xx": 1, "errors_5xx": 0,
  "p50_ms": 1.8, "p95_ms": 12.4, "p99_ms": 20.1, "avg_ms": 3.2, "max_ms": 20.1
}
```

Percentiles use nearest-rank over the retained samples (capped at 4096). No
samples → all latency values are `0`. The same summary is pushed as `http` in
WebSocket `stats` frames, but only to connections whose user has the `admin`
role; the field is omitted for non-admin clients.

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
  "streams": [ Stream ],
  "http": { "window_seconds": 300, "requests": 12, "errors_4xx": 0, "errors_5xx": 0,
            "p50_ms": 1.8, "p95_ms": 8.4, "p99_ms": 12.1, "avg_ms": 2.5, "max_ms": 12.1 }
}
```

- `inbound_bps` = sum of active streams' inbound bitrate (bits/sec).
- `outbound_bps` = sum of relay worker bitrates across active streams.
- `http` = the rolling API latency summary (same shape as `LatencySummary` from
  `GET /api/v1/access-log`); included only on admin connections (re-read on
  every tick, so a demoted user stops receiving it) and omitted otherwise.
- `streams` uses the same `Stream` shape as `GET /streams` (including `state`
  and, while reconnecting, `grace_until`; `recording` while a DVR recording
  session exists; and `relays` with `state`,
  `dropped_frames`, `reconnect_count`, `last_error`, `last_error_class`,
  `retry_exhausted`, `bitrate_kbps`, `bytes_sent`, `queue_len`).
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
  - When the publisher reconnects inside the ingest grace period, an in-progress
    FLV response ends cleanly at the publisher epoch change so the player
    reconnects and receives a fresh FLV header matching the resumed publisher's
    tracks (for example audio turned on/off). Relayed RTMP targets instead keep
    their connection and continue monotonically from the last sent timestamp.

## Webhooks / Alerting (admin only; non-admin → `403`)

Admins can register outbound webhooks that are notified when something goes
wrong while streaming. Delivery is asynchronous through a bounded queue on a
dedicated background worker (it never blocks ingest or relays); a full queue
drops the event and increments a dropped counter. Requests time out after 10
seconds and are subject to an SSRF guard: loopback, private and link-local
addresses are refused at save time and again after DNS resolution at delivery
time (set `ALERT_ALLOW_PRIVATE_NETWORKS=true` only for tests). Redirects are
followed only when they stay on the same scheme and host, at most 3 hops, and
without a `Referer` header, so webhook URL tokens and alert bodies never reach
another origin or travel in plaintext after HTTPS. Identical
`(webhook, event, dedupe key)` notifications are suppressed for
`ALERT_COOLDOWN_SEC` seconds (default 60; `0` disables). On shutdown the
in-flight request is canceled and queued events are dropped.

Event names:

- `ingest.disconnected` — a publisher disconnected unexpectedly (network drop,
  encoder crash) and did not reconnect within the ingest grace period
  (`INGEST_GRACE_PERIOD_SEC`, default 10s; with `0` the alert is emitted
  immediately on disconnect). Not emitted for a clean publisher-initiated unpublish
  (`FCUnpublish`/`closeStream`/`deleteStream`), an admin kick, stream-key
  rotation/disable/delete, account deactivation/deletion, post-connect
  authorization revocation, a replacement publish, or a server shutdown.
- `ingest.stalled` — a live publisher's connection is open but no audio/video
  packets arrived for `ALERT_STALL_SEC` seconds (default 15; `0` disables).
- `relay.disconnected` — a relay worker lost its connection to the platform.
- `relay.retry_exhausted` — a relay worker stopped auto-reconnecting: either a
  permanent error (invalid URL, blocked address, explicit platform rejection)
  or `RELAY_MAX_RETRIES` consecutive failed attempts (default 10; `0` =
  unlimited), where a failed attempt is a failed connect or a connection that
  dropped before staying up for 30 seconds.
- `tls.reload_failed` — the RTMPS certificate could not be loaded at startup,
  during a background retry, or while hot-reloading on a TLS handshake. Port
  bind failures are logged but do not emit this event.

Webhook payloads and API responses never contain stream keys, relay stream
secrets, webhook URLs, bot tokens or signing secrets. Payload text (the
`sanitize` boundary) redacts any occurrence of the relay secret and URL
credentials.

`Webhook`:

```json
{
  "id": 1, "name": "Ops Discord", "kind": "discord",
  "url": "https://discord.com/••••••••",
  "secret": "", "has_secret": false,
  "bot_token": "", "chat_id": "",
  "events": ["ingest.disconnected", "ingest.stalled", "relay.disconnected", "relay.retry_exhausted", "tls.reload_failed"],
  "is_enabled": true,
  "created_at": "2026-12-23T01:00:00Z", "updated_at": "2026-12-23T01:00:00Z"
}
```

- `kind` (immutable after creation):
  - `generic` — POSTs the JSON payload below to `url` (http/https). Every
    request carries `X-RTMP-Relay-Event: <event name>`. An optional signing
    `secret` adds `X-RTMP-Relay-Signature: sha256=<hex HMAC-SHA256 of the raw
    request body>`.
  - `discord` — POSTs `{"username": "RTMP Relay", "content": "**title**\nmessage",
    "allowed_mentions": {"parse": []}}` to the Discord webhook `url`.
  - `telegram` — `bot_token` + `chat_id`; calls
    `https://api.telegram.org/bot<bot_token>/sendMessage` with
    `{"chat_id", "text", "disable_web_page_preview": true}`. `url` is `""`.
- `url`: **masked** as `scheme://host/••••••••` in every response. `secret` and
  `bot_token` are masked (last 4 characters visible) and `has_secret` reports
  whether a signing secret is stored. `chat_id` is not a secret and is returned
  as-is.
- `events`: any subset (possibly empty) of the event names above. Unknown event
  names → `400`.

Generic payload:

```json
{
  "event": "relay.retry_exhausted",
  "severity": "error",
  "title": "Relay stopped retrying: YouTube Main",
  "message": "Relay target \"YouTube Main\" (youtube) stopped reconnecting after a permanent error that retrying cannot fix: rtmp: publish rejected: NetStream.Publish.BadName (Invalid stream key)",
  "timestamp": "2026-12-23T01:02:03Z",
  "data": { "relay_id": 7, "relay_name": "YouTube Main", "platform": "youtube",
            "stream_key_id": 3, "stream_key_title": "Main OBS", "username": "admin",
            "error": "rtmp: publish rejected: NetStream.Publish.BadName (Invalid stream key)",
            "error_class": "permanent", "retry_exhausted": true,
            "consecutive_failures": 0, "reconnect_count": 0, "is_one_time": false }
}
```

For a retryable exhaustion the message reads
`Relay target "<name>" (<platform>) stopped reconnecting after <N> consecutive failed reconnect attempts: <error>`
and `consecutive_failures` is `N`. One-time targets append a hint to update the
stream secret before the next broadcast.

`severity` is `warning` or `error`; `data` holds only non-secret identifiers
and the sanitized error message. Other events use the same envelope with:
`ingest.disconnected` (`stream_key_id`, `stream_key_title`, `app`, `username`,
`duration_seconds`, `remote_addr`), `ingest.stalled` (those ids plus
`stalled_seconds`, `last_media_seconds_ago`), `relay.disconnected` (the relay
fields above with `error_class: "retryable"`, `retry_exhausted: false`,
`consecutive_failures: 0`, `reconnect_count`), and `tls.reload_failed`
(`stage`: `startup` | `background_retry` | `hot_reload`, `error`). Test
notifications use `event: "webhook.test"`, `severity: "info"`, `data: {}`.

Endpoints:

- `GET /api/v1/webhooks` → `{ "webhooks": [Webhook] }` (ascending id order)
- `POST /api/v1/webhooks` — body `{ "name", "kind", "url"?, "secret"?, "bot_token"?, "chat_id"?, "events"?, "is_enabled"? }` (`events` defaults to all events, `is_enabled` defaults to `true`; `url` required for `generic`/`discord`, `bot_token` and `chat_id` required for `telegram`; `name` 1–64 chars; at most 32 webhooks) → `201 { "webhook": Webhook }`
- `PUT /api/v1/webhooks/{id}` — body any subset of `{ "name", "url", "secret", "bot_token", "chat_id", "events", "is_enabled", "clear_secret" }`; an omitted/empty `url`, `secret` or `bot_token` keeps the stored value; `clear_secret: true` removes the signing secret (generic only); `kind` cannot be changed → `200 { "webhook": Webhook }`
- `DELETE /api/v1/webhooks/{id}` → `200 { "ok": true }`
- `POST /api/v1/webhooks/{id}/test` — sends a `webhook.test` notification synchronously, ignoring `is_enabled`, `events` and cooldown → `200 { "ok": true }`, or `502 { "error": "test notification failed: <sanitized reason>" }`

## Audit Log (admin only; non-admin → `403`)

Key write operations are recorded in the SQLite `audit_logs` table (see
[`README.md`](../README.md) for the full action list). Every entry stores the
timestamp, actor id / username / role, action name, non-sensitive target
identifier (`target_type`, `target_id`, `target_name`), source IP, result
(`success` or `failure`) and HTTP status code. A request is recorded as
`failure` when its HTTP status is `>= 400`. `detail` only contains whitelisted
metadata; sensitive keys (password, secret, token, stream_key, url, hash, …)
and values are stripped before insertion. Passwords, stream keys, relay stream
secrets, webhook URLs / secrets / bot tokens and JWT values are never stored.

- `GET /api/v1/audit-logs?limit=50&offset=0&action=&actor=&result=&target_type=&q=`
  - `limit`: 1–200 (default 50). `offset`: ≥ 0 (default 0). `result`:
    `success` | `failure`; other values → `400`. `action`, `actor` (matches
    username) and `target_type` are exact filters; `q` is a case-insensitive
    substring search across action, actor, target fields and ip.
  - → `200 { "entries": [AuditEntry], "total": 123, "limit": 50, "offset": 0 }`,
    newest first.

`AuditEntry`:

```json
{
  "id": 91, "time": "2026-12-23T05:00:00.123Z",
  "actor_id": 1, "actor_username": "admin", "actor_role": "admin",
  "action": "relay.update", "target_type": "relay", "target_id": "4",
  "target_name": "YT Main", "ip": "203.0.113.5",
  "result": "success", "status_code": 200,
  "detail": { "fields": ["stream_secret", "name"] }
}
```

`status_code` is omitted when zero; `detail` is omitted when empty. Retention
is configured with `AUDIT_LOG_RETENTION_DAYS` (default 90, `0` = no age
pruning) and `AUDIT_LOG_MAX_ENTRIES` (default 10000, `0` = unlimited); pruning
runs after each insert. Audit write failures are logged and never fail the
underlying request.

## Config Export & Import (admin only; non-admin → `403`)

### Export

- `GET /api/v1/config/export` → `200` JSON attachment
  (`Content-Disposition: attachment; filename="rtmp-relay-config-YYYYMMDD-HHMMSSZ.json"`,
  `Cache-Control: no-store`).

```json
{
  "schema_version": 1,
  "exported_at": "2026-12-23T05:00:00Z",
  "omitted_fields": [
    "users.password_hash", "stream_keys.stream_key", "relays.stream_secret",
    "relays.rtmp_url_userinfo", "relays.rtmp_url_query",
    "webhooks.url", "webhooks.secret", "webhooks.bot_token"
  ],
  "users": [{ "username": "alice", "role": "user", "is_active": true }],
  "stream_keys": [{ "owner": "alice", "app_name": "live", "title": "Main Key", "is_enabled": true, "record_enabled": false }],
  "relays": [{ "owner": "alice", "platform": "youtube", "name": "YT Main", "rtmp_url": "rtmp://a.rtmp.youtube.com/live2", "is_enabled": true, "is_one_time": false, "candidate_stream_key": { "owner": "alice", "app_name": "live", "title": "Main Key" } }],
  "bindings": [{ "stream_key": { "owner": "alice", "app_name": "live", "title": "Main Key" }, "relay": { "owner": "alice", "platform": "youtube", "name": "YT Main" }, "is_enabled": true }],
  "webhooks": [{ "name": "Ops Hook", "kind": "generic", "events": ["ingest.disconnected"], "is_enabled": true }]
}
```

Every secret field is omitted and listed in `omitted_fields`; webhooks include
`chat_id` (only for `telegram`). `relays.rtmp_url` is exported as the base
URL only: embedded userinfo, query string and fragment (which may carry
publish tokens) are stripped. Bindings are ordered by relay id, then stream key
id and each carries its persistent per-key switch as `is_enabled`. A relay with
a configured candidate key includes it as `candidate_stream_key` (the same
`owner` / `app_name` / `title` reference used by bindings); it is omitted when
no candidate is set.

### Import

- `POST /api/v1/config/import?dry_run=true|false` — body is the export JSON
  (`Content-Type: application/json`, max **1 MiB** → `413`; unknown JSON fields
  and trailing data → `400`).
  - `schema_version` must be `1`. Caps: 1000 users, 5000 stream keys, 5000
    relays, 20000 bindings, 32 webhooks total.
  - Validation covers username / role, app name / title, relay platform and
    `rtmp_url` (scheme/host rules; loopback/private/link-local hosts are
    rejected unless `RELAY_ALLOW_PRIVATE_NETWORKS=true`; userinfo/query/fragment
    are rejected — store query secrets in `stream_secret`), binding references,
    `candidate_stream_key` (must be listed in `stream_keys` and bound to its
    relay in `bindings`), webhook name / kind / events / `chat_id` rules
    (telegram requires a valid `chat_id`), duplicate usernames/bindings and that
    every stream key / relay owner exists in `users` or the database.
  - Identity keys: users by `username`; stream keys by
    `owner + app_name + title`; relays by `owner + platform + name`; webhooks by
    `name`; bindings by both ends. Existing users are always skipped (roles,
    active flag and password hash are not changed). New users are created with
    an unusable password (`!`) until an admin resets it.
  - Duplicate stream-key, relay or webhook identities inside the uploaded file
    (or multiple existing database rows matching one identity) are skipped with
    a warning, so an export of a database that contains legitimate duplicate
    identities can be re-imported safely.
  - New stream keys get freshly generated `sk_` secrets; updates only adjust
    `is_enabled` / `record_enabled` and never overwrite an existing secret. A
    relay's `candidate_stream_key` is resolved to the existing or newly created
    stream key; the reference must pass validation (listed in `stream_keys` and
    bound to its relay in `bindings`, otherwise the whole import is rejected
    with `400`). If the referenced key or relay identity is ambiguous in the
    database (multiple existing rows match) or the planned binding is skipped,
    the candidate is skipped with a warning instead; setting a candidate counts
    as a relay update.
  - For an existing relay whose stored URL has hidden userinfo/query parts and
    whose imported base URL is unchanged, those hidden parts are preserved; if
    the base URL changes they are cleared with a warning.
  - New non-one-time relays and all new webhooks are created disabled with a
    warning because secrets are not exported; one-time relays can stay enabled.
    Existing relays/webhooks keep their stored secrets and update
    URL/name/flags/events (webhooks are disabled if their credentials are now
    missing; a same-name webhook with a different `kind` is skipped with a
    warning). Multiple existing matches are skipped with a warning. Data not
    listed in the file is never deleted.
  - Each binding's `is_enabled` is its persistent per-key switch. Exports made
    before per-key switches existed omit the field, which means no switch
    intent: newly created bindings default to `true`, while existing bindings
    keep their stored switch (an off binding is not re-enabled). New bindings
    are created with the imported switch state; an existing binding whose
    explicitly imported `is_enabled` differs is updated (counted as a binding
    `update`, hot-applied to live streams and rolled back on a failed apply).
    Temporary per-broadcast overrides are never exported or imported.
  - `dry_run=true` (default `false`) only validates and diffs: it writes nothing
    and is not audited. Applying records a `config.import` audit entry with
    `added` / `updated` / `skipped` counts; a failed apply is audited as
    `failure`. If any write fails mid-apply, earlier writes are compensated in
    reverse order before returning `500` and live hub/relay side effects are
    only triggered after every database write succeeds.
  - → `200 ConfigImportResult`:

```json
{
  "dry_run": true, "applied": false, "schema_version": 1,
  "summary": { "added": 5, "updated": 3, "skipped": 7 },
  "sections": {
    "users": { "added": 1, "updated": 0, "skipped": 3 },
    "stream_keys": { "added": 1, "updated": 1, "skipped": 1 },
    "relays": { "added": 1, "updated": 1, "skipped": 1 },
    "bindings": { "added": 1, "updated": 0, "skipped": 2 },
    "webhooks": { "added": 1, "updated": 1, "skipped": 0 }
  },
  "warnings": ["relay \"Backup\" imported disabled: stream secret is not exported; re-enter it"]
}
```

`applied` is `true` only for a non-dry-run request that wrote the changes;
`warnings` is omitted when empty. Errors → `400 { "error": "..." }` with
validation details, `413` for oversized bodies, `500 { "error": "config import
failed" }` on database errors (details are only logged).

## Static WebUI

All non-`/api`, non-`/live` paths serve the embedded Svelte SPA; unknown paths
fall back to `index.html` (client-side routing).
