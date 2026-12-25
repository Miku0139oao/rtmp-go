import { t } from './i18n/index.svelte';
import type {
  AccessLogResponse,
  AuditLogQuery,
  AuditLogResponse,
  BroadcastPlanCancelResponse,
  BroadcastPlanResponse,
  BroadcastPlanTarget,
  ConfigImportResult,
  CreateRelayInput,
  CreateStreamKeyInput,
  CreateUserInput,
  CreateWebhookInput,
  LoginResponse,
  MeResponse,
  Passkey,
  PasskeyBeginResponse,
  Platform,
  PublicKeyCredentialCreationOptionsJSON,
  PublicKeyCredentialRequestOptionsJSON,
  RcloneConfigWriteResult,
  RcloneRemoteSpec,
  RcloneRemoteTestResult,
  RecordingDestinationTestResult,
  RecordingSettingsOverrides,
  RecordingSettingsView,
  RecordingUpload,
  RecordingUploadList,
  RecordingUploadState,
  Relay,
  ServerInfo,
  Stream,
  StreamKey,
  UpdateRelayInput,
  UpdateStreamKeyInput,
  UpdateUserInput,
  UpdateWebhookInput,
  User,
  Webhook
} from './types';

const API_BASE = '/api/v1';

export class ApiError extends Error {
  status: number;

  constructor(status: number, message: string) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
  }
}

type UnauthorizedHandler = () => void;
let unauthorizedHandler: UnauthorizedHandler | null = null;

export function setUnauthorizedHandler(handler: UnauthorizedHandler | null): void {
  unauthorizedHandler = handler;
}

interface RequestOptions extends Omit<RequestInit, 'body'> {
  body?: unknown;
  skipAuthRedirect?: boolean;
}

async function request<T>(path: string, options: RequestOptions = {}): Promise<T> {
  const { body, skipAuthRedirect = false, headers: rawHeaders, ...rest } = options;
  const headers = new Headers(rawHeaders);
  headers.set('Accept', 'application/json');

  let serializedBody: BodyInit | undefined;
  if (body !== undefined) {
    headers.set('Content-Type', 'application/json');
    serializedBody = JSON.stringify(body);
  }

  let response: Response;
  try {
    response = await fetch(`${API_BASE}${path}`, {
      ...rest,
      headers,
      body: serializedBody,
      credentials: 'include'
    });
  } catch {
    throw new ApiError(0, t('errors.network'));
  }

  const contentType = response.headers.get('content-type') ?? '';
  let data: unknown = null;
  if (contentType.includes('application/json')) {
    try {
      data = await response.json();
    } catch {
      data = null;
    }
  } else {
    const text = await response.text().catch(() => '');
    data = text ? { error: text } : null;
  }

  if (!response.ok) {
    const message =
      data && typeof data === 'object' && 'error' in data && typeof data.error === 'string'
        ? data.error
        : t('errors.requestFailed', { status: response.status });

    if (response.status === 401 && !skipAuthRedirect && unauthorizedHandler) {
      unauthorizedHandler();
    }
    throw new ApiError(response.status, message);
  }

  return data as T;
}

export const api = {
  // Auth
  login(username: string, password: string): Promise<LoginResponse> {
    return request<LoginResponse>('/auth/login', {
      method: 'POST',
      body: { username, password },
      skipAuthRedirect: true
    });
  },
  logout(): Promise<{ ok: boolean }> {
    // Send an empty JSON body so the request carries Content-Type: application/json,
    // matching the server's same-origin/JSON CSRF checks on the auth endpoints.
    return request<{ ok: boolean }>('/auth/logout', {
      method: 'POST',
      body: {},
      skipAuthRedirect: true
    });
  },
  me(skipAuthRedirect = true): Promise<MeResponse> {
    return request<MeResponse>('/auth/me', { skipAuthRedirect });
  },

  // Passkeys (WebAuthn)
  passkeyLoginBegin(
    username?: string
  ): Promise<PasskeyBeginResponse<PublicKeyCredentialRequestOptionsJSON>> {
    const trimmed = username?.trim();
    return request<PasskeyBeginResponse<PublicKeyCredentialRequestOptionsJSON>>(
      '/auth/passkey/login/begin',
      {
        method: 'POST',
        body: trimmed ? { username: trimmed } : {},
        skipAuthRedirect: true
      }
    );
  },
  passkeyLoginFinish(sessionId: string, credential: unknown): Promise<LoginResponse> {
    return request<LoginResponse>('/auth/passkey/login/finish', {
      method: 'POST',
      body: { session_id: sessionId, credential },
      skipAuthRedirect: true
    });
  },
  passkeyRegisterBegin(
    password: string
  ): Promise<PasskeyBeginResponse<PublicKeyCredentialCreationOptionsJSON>> {
    return request<PasskeyBeginResponse<PublicKeyCredentialCreationOptionsJSON>>(
      '/auth/passkeys/register/begin',
      {
        method: 'POST',
        body: { password }
      }
    );
  },
  passkeyRegisterFinish(
    sessionId: string,
    name: string | undefined,
    credential: unknown
  ): Promise<{ passkey: Passkey }> {
    const trimmedName = name?.trim();
    const body: { session_id: string; name?: string; credential: unknown } = {
      session_id: sessionId,
      credential
    };
    if (trimmedName) {
      body.name = trimmedName;
    }
    return request<{ passkey: Passkey }>('/auth/passkeys/register/finish', {
      method: 'POST',
      body
    });
  },
  listPasskeys(): Promise<{ passkeys: Passkey[] }> {
    return request<{ passkeys: Passkey[] }>('/auth/passkeys');
  },
  deletePasskey(id: number): Promise<{ ok: boolean }> {
    return request<{ ok: boolean }>(`/auth/passkeys/${id}`, {
      method: 'DELETE'
    });
  },

  // Server info
  getServerInfo(): Promise<ServerInfo> {
    return request<ServerInfo>('/server-info');
  },

  // Recordings (cloud upload)
  listRecordings(
    params: { limit?: number; offset?: number; state?: RecordingUploadState | '' } = {}
  ): Promise<RecordingUploadList> {
    const query = new URLSearchParams();
    if (params.limit !== undefined) {
      query.set('limit', String(params.limit));
    }
    if (params.offset !== undefined) {
      query.set('offset', String(params.offset));
    }
    if (params.state) {
      query.set('state', params.state);
    }
    const qs = query.toString();
    return request<RecordingUploadList>(qs ? `/recordings?${qs}` : '/recordings');
  },
  retryRecording(id: number): Promise<{ recording: RecordingUpload }> {
    return request<{ recording: RecordingUpload }>(`/recordings/${id}/retry`, {
      method: 'POST'
    });
  },

  // Recording settings (admin only)
  getRecordingSettings(): Promise<RecordingSettingsView> {
    return request<RecordingSettingsView>('/recordings/settings');
  },
  updateRecordingSettings(
    overrides: RecordingSettingsOverrides
  ): Promise<RecordingSettingsView> {
    return request<RecordingSettingsView>('/recordings/settings', {
      method: 'PUT',
      body: { overrides }
    });
  },
  testRecordingDestination(): Promise<RecordingDestinationTestResult> {
    return request<RecordingDestinationTestResult>('/recordings/settings/test', {
      method: 'POST'
    });
  },
  writeRcloneConfig(content: string): Promise<RcloneConfigWriteResult> {
    return request<RcloneConfigWriteResult>('/recordings/settings/rclone-config', {
      method: 'POST',
      body: { content }
    });
  },
  testRcloneRemote(spec: RcloneRemoteSpec): Promise<RcloneRemoteTestResult> {
    return request<RcloneRemoteTestResult>('/recordings/settings/rclone-remote/test', {
      method: 'POST',
      body: spec
    });
  },
  configureRcloneRemote(spec: RcloneRemoteSpec): Promise<RecordingSettingsView> {
    return request<RecordingSettingsView>('/recordings/settings/rclone-remote', {
      method: 'POST',
      body: spec
    });
  },

  // Streams
  listStreams(): Promise<{ streams: Stream[] }> {
    return request<{ streams: Stream[] }>('/streams');
  },
  kickStream(id: number): Promise<{ ok: boolean }> {
    return request<{ ok: boolean }>(`/streams/${id}`, { method: 'DELETE' });
  },

  // Stream Keys
  listStreamKeys(): Promise<{ stream_keys: StreamKey[] }> {
    return request<{ stream_keys: StreamKey[] }>('/stream-keys');
  },
  createStreamKey(input: CreateStreamKeyInput): Promise<{ stream_key: StreamKey }> {
    return request<{ stream_key: StreamKey }>('/stream-keys', {
      method: 'POST',
      body: input
    });
  },
  updateStreamKey(id: number, input: UpdateStreamKeyInput): Promise<{ stream_key: StreamKey }> {
    return request<{ stream_key: StreamKey }>(`/stream-keys/${id}`, {
      method: 'PUT',
      body: input
    });
  },
  deleteStreamKey(id: number): Promise<{ ok: boolean }> {
    return request<{ ok: boolean }>(`/stream-keys/${id}`, { method: 'DELETE' });
  },

  // Relays
  listAllRelays(): Promise<{ relays: Relay[] }> {
    return request<{ relays: Relay[] }>('/relays');
  },
  createRelayStandalone(payload: {
    platform: Platform;
    name: string;
    rtmp_url: string;
    stream_secret?: string;
    is_enabled?: boolean;
    is_one_time?: boolean;
    stream_key_ids?: number[];
    user_id?: number;
  }): Promise<{ relay: Relay }> {
    return request<{ relay: Relay }>('/relays', {
      method: 'POST',
      body: payload
    });
  },
  setRelayStreamKeys(relayId: number, streamKeyIds: number[]): Promise<{ relay: Relay }> {
    return request<{ relay: Relay }>(`/relays/${relayId}/stream-keys`, {
      method: 'PUT',
      body: { stream_key_ids: streamKeyIds }
    });
  },
  setRelayBindingEnabled(
    relayId: number,
    streamKeyId: number,
    enabled: boolean
  ): Promise<{ relay: Relay }> {
    return request<{ relay: Relay }>(`/relays/${relayId}/stream-keys/${streamKeyId}`, {
      method: 'PUT',
      body: { enabled }
    });
  },
  setRelayLiveOverride(
    streamKeyId: number,
    relayId: number,
    enabled: boolean | null
  ): Promise<{ relay: Relay }> {
    return request<{ relay: Relay }>(`/stream-keys/${streamKeyId}/relays/${relayId}/live`, {
      method: 'PUT',
      body: { enabled }
    });
  },
  setBroadcastPlan(
    streamKeyId: number,
    targets: BroadcastPlanTarget[]
  ): Promise<BroadcastPlanResponse> {
    return request<BroadcastPlanResponse>(`/stream-keys/${streamKeyId}/broadcast-plan`, {
      method: 'PUT',
      body: { targets }
    });
  },
  cancelBroadcastPlan(streamKeyId: number): Promise<BroadcastPlanCancelResponse> {
    return request<BroadcastPlanCancelResponse>(`/stream-keys/${streamKeyId}/broadcast-plan`, {
      method: 'DELETE'
    });
  },
  listRelays(streamKeyId: number): Promise<{ relays: Relay[] }> {
    return request<{ relays: Relay[] }>(`/stream-keys/${streamKeyId}/relays`);
  },
  bindRelay(streamKeyId: number, relayId: number): Promise<{ relay: Relay }> {
    return request<{ relay: Relay }>(`/stream-keys/${streamKeyId}/relays/${relayId}`, {
      method: 'PUT'
    });
  },
  unbindRelay(streamKeyId: number, relayId: number): Promise<{ ok: boolean }> {
    return request<{ ok: boolean }>(`/stream-keys/${streamKeyId}/relays/${relayId}`, {
      method: 'DELETE'
    });
  },
  getRelaySecret(id: number): Promise<{ id: number; stream_secret: string }> {
    return request<{ id: number; stream_secret: string }>(`/relays/${id}/secret`);
  },
  createRelay(streamKeyId: number, input: CreateRelayInput): Promise<{ relay: Relay }> {
    return request<{ relay: Relay }>(`/stream-keys/${streamKeyId}/relays`, {
      method: 'POST',
      body: input
    });
  },
  updateRelay(id: number, input: UpdateRelayInput): Promise<{ relay: Relay }> {
    return request<{ relay: Relay }>(`/relays/${id}`, {
      method: 'PUT',
      body: input
    });
  },
  deleteRelay(id: number): Promise<{ ok: boolean }> {
    return request<{ ok: boolean }>(`/relays/${id}`, { method: 'DELETE' });
  },
  toggleRelay(id: number, enabled?: boolean): Promise<{ relay: Relay }> {
    const body = enabled === undefined ? {} : { enabled };
    return request<{ relay: Relay }>(`/relays/${id}/toggle`, {
      method: 'POST',
      body
    });
  },
  restartRelay(id: number): Promise<{ ok: boolean; restarted: boolean }> {
    return request<{ ok: boolean; restarted: boolean }>(`/relays/${id}/restart`, {
      method: 'POST'
    });
  },
  setRelayCandidate(id: number, streamKeyId: number | null): Promise<{ relay: Relay }> {
    return request<{ relay: Relay }>(`/relays/${id}/candidate`, {
      method: 'PUT',
      body: { stream_key_id: streamKeyId }
    });
  },

  // Access Log (admin only)
  getAccessLog(params: { limit?: number; kind?: string } = {}): Promise<AccessLogResponse> {
    const query = new URLSearchParams();
    if (params.limit !== undefined) {
      query.set('limit', String(params.limit));
    }
    if (params.kind) {
      query.set('kind', params.kind);
    }
    const qs = query.toString();
    return request<AccessLogResponse>(qs ? `/access-log?${qs}` : '/access-log');
  },

  // Webhooks / Alerting (admin only)
  async listWebhooks(): Promise<Webhook[]> {
    const res = await request<{ webhooks: Webhook[] }>('/webhooks');
    return Array.isArray(res.webhooks) ? res.webhooks : [];
  },
  async createWebhook(input: CreateWebhookInput): Promise<Webhook> {
    const res = await request<{ webhook: Webhook }>('/webhooks', {
      method: 'POST',
      body: input
    });
    return res.webhook;
  },
  async updateWebhook(id: number, input: UpdateWebhookInput): Promise<Webhook> {
    const res = await request<{ webhook: Webhook }>(`/webhooks/${id}`, {
      method: 'PUT',
      body: input
    });
    return res.webhook;
  },
  async deleteWebhook(id: number): Promise<void> {
    await request<{ ok: boolean }>(`/webhooks/${id}`, { method: 'DELETE' });
  },
  async testWebhook(id: number): Promise<void> {
    await request<{ ok: boolean }>(`/webhooks/${id}/test`, {
      method: 'POST',
      body: {}
    });
  },

  // Users (admin only)
  listUsers(): Promise<{ users: User[] }> {
    return request<{ users: User[] }>('/users');
  },
  createUser(input: CreateUserInput): Promise<{ user: User }> {
    return request<{ user: User }>('/users', {
      method: 'POST',
      body: input
    });
  },
  updateUser(id: number, input: UpdateUserInput): Promise<{ user: User }> {
    return request<{ user: User }>(`/users/${id}`, {
      method: 'PUT',
      body: input
    });
  },
  deleteUser(id: number): Promise<{ ok: boolean }> {
    return request<{ ok: boolean }>(`/users/${id}`, { method: 'DELETE' });
  },

  // Audit Log (admin only)
  listAuditLogs(params: AuditLogQuery = {}): Promise<AuditLogResponse> {
    const query = new URLSearchParams();
    if (params.limit !== undefined) {
      query.set('limit', String(params.limit));
    }
    if (params.offset !== undefined) {
      query.set('offset', String(params.offset));
    }
    if (params.action?.trim()) {
      query.set('action', params.action.trim());
    }
    if (params.actor?.trim()) {
      query.set('actor', params.actor.trim());
    }
    if (params.result === 'success' || params.result === 'failure') {
      query.set('result', params.result);
    }
    if (params.target_type?.trim()) {
      query.set('target_type', params.target_type.trim());
    }
    if (params.q?.trim()) {
      query.set('q', params.q.trim());
    }
    const qs = query.toString();
    return request<AuditLogResponse>(qs ? `/audit-logs?${qs}` : '/audit-logs');
  },

  // Config Export / Import (admin only)
  async exportConfig(): Promise<string> {
    let response: Response;
    try {
      response = await fetch(`${API_BASE}/config/export`, {
        credentials: 'include'
      });
    } catch {
      throw new ApiError(0, t('errors.network'));
    }

    if (!response.ok) {
      const contentType = response.headers.get('content-type') ?? '';
      let data: unknown = null;
      if (contentType.includes('application/json')) {
        try {
          data = await response.json();
        } catch {
          data = null;
        }
      } else {
        const text = await response.text().catch(() => '');
        data = text ? { error: text } : null;
      }

      const message =
        data && typeof data === 'object' && 'error' in data && typeof data.error === 'string'
          ? data.error
          : t('errors.requestFailed', { status: response.status });

      if (response.status === 401 && unauthorizedHandler) {
        unauthorizedHandler();
      }
      throw new ApiError(response.status, message);
    }

    const disposition = response.headers.get('content-disposition') ?? '';
    const filename = parseContentDispositionFilename(disposition) ?? 'rtmp-relay-config.json';
    const blob = await response.blob();
    const url = URL.createObjectURL(blob);
    const link = document.createElement('a');
    link.href = url;
    link.download = filename;
    document.body.appendChild(link);
    link.click();
    link.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
    return filename;
  },

  async importConfig(file: File, dryRun: boolean): Promise<ConfigImportResult> {
    let response: Response;
    try {
      response = await fetch(`${API_BASE}/config/import?dry_run=${dryRun ? 'true' : 'false'}`, {
        method: 'POST',
        credentials: 'include',
        headers: {
          Accept: 'application/json',
          'Content-Type': 'application/json'
        },
        body: file
      });
    } catch {
      throw new ApiError(0, t('errors.network'));
    }

    const contentType = response.headers.get('content-type') ?? '';
    let data: unknown = null;
    if (contentType.includes('application/json')) {
      try {
        data = await response.json();
      } catch {
        data = null;
      }
    } else {
      const text = await response.text().catch(() => '');
      data = text ? { error: text } : null;
    }

    if (!response.ok) {
      const message =
        data && typeof data === 'object' && 'error' in data && typeof data.error === 'string'
          ? data.error
          : t('errors.requestFailed', { status: response.status });

      if (response.status === 401 && unauthorizedHandler) {
        unauthorizedHandler();
      }
      throw new ApiError(response.status, message);
    }

    return data as ConfigImportResult;
  }
};

function parseContentDispositionFilename(header: string): string | null {
  if (!header) return null;
  const utf8Match = header.match(/filename\*\s*=\s*UTF-8''([^;]+)/i);
  if (utf8Match?.[1]) {
    try {
      const decoded = decodeURIComponent(utf8Match[1].trim()).replace(/[/\\]/g, '').trim();
      if (decoded) return decoded;
    } catch {
      // Fallback to standard filename parameter below
    }
  }
  const match = header.match(/filename\s*=\s*"?([^";]+)"?/i);
  if (match?.[1]) {
    const cleaned = match[1].trim().replace(/[/\\]/g, '').trim();
    if (cleaned) return cleaned;
  }
  return null;
}
