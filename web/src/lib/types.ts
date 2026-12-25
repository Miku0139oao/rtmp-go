import { t } from './i18n/index.svelte';

export type UserRole = 'admin' | 'user';

export interface User {
  id: number;
  username: string;
  role: UserRole;
  is_active: boolean;
  created_at: string;
}

export interface LoginResponse {
  token: string;
  user: User;
}

export interface MeResponse {
  user: User;
}

export interface Passkey {
  id: number;
  name: string;
  created_at: string;
  last_used_at: string | null;
  backup_eligible: boolean;
  backup_state: boolean;
  transports: string[];
  attachment: string;
}

export interface PasskeyCredentialDescriptorJSON {
  type: PublicKeyCredentialType;
  id: string;
  transports?: string[];
}

export interface PublicKeyCredentialCreationOptionsJSON {
  rp: PublicKeyCredentialRpEntity;
  user: {
    id: string;
    name: string;
    displayName: string;
  };
  challenge: string;
  pubKeyCredParams: PublicKeyCredentialParameters[];
  timeout?: number;
  excludeCredentials?: PasskeyCredentialDescriptorJSON[];
  authenticatorSelection?: AuthenticatorSelectionCriteria;
  attestation?: AttestationConveyancePreference;
  extensions?: AuthenticationExtensionsClientInputs;
  [key: string]: unknown;
}

export interface PublicKeyCredentialRequestOptionsJSON {
  challenge: string;
  timeout?: number;
  rpId?: string;
  allowCredentials?: PasskeyCredentialDescriptorJSON[];
  userVerification?: UserVerificationRequirement;
  extensions?: AuthenticationExtensionsClientInputs;
  [key: string]: unknown;
}

export interface PasskeyBeginResponse<
  T = PublicKeyCredentialCreationOptionsJSON | PublicKeyCredentialRequestOptionsJSON
> {
  session_id: string;
  publicKey: T;
}

export interface PasskeyRegistrationCredentialJSON {
  id: string;
  rawId: string;
  type: string;
  response: {
    clientDataJSON: string;
    attestationObject: string;
    transports: string[];
  };
  clientExtensionResults: AuthenticationExtensionsClientOutputs;
  authenticatorAttachment?: string;
}

export interface PasskeyAssertionCredentialJSON {
  id: string;
  rawId: string;
  type: string;
  response: {
    clientDataJSON: string;
    authenticatorData: string;
    signature: string;
    userHandle?: string;
  };
  clientExtensionResults: AuthenticationExtensionsClientOutputs;
}

export interface ServerInfo {
  public_domain: string;
  rtmp_enabled: boolean;
  rtmp_port: number;
  rtmps_enabled: boolean;
  rtmps_port: number;
  rtmps_public_host?: string;
  rtmps_public_port?: number;
  record_enabled: boolean;
  record_cloud_enabled: boolean;
  record_cloud_remote?: string;
  record_cloud_keep_local?: boolean;
  record_cloud_max_attempts?: number;
  version?: string;
  commit?: string;
  built_at?: string;
}

export interface BroadcastPlanSummary {
  pending_overrides: number;
  live_overrides: number;
  revertible_defaults: number;
}

export interface StreamKey {
  id: number;
  user_id: number;
  username: string;
  app_name: string;
  stream_key: string;
  title: string;
  is_enabled: boolean;
  record_enabled: boolean;
  created_at: string;
  is_live: boolean;
  relay_count: number;
  enabled_relay_count: number;
  broadcast_plan: BroadcastPlanSummary;
}

export type Platform = 'douyin' | 'bilibili' | 'youtube' | 'twitch' | 'facebook' | 'custom';

export type RelayState =
  | 'connected'
  | 'connecting'
  | 'reconnecting'
  | 'error'
  | 'disabled'
  | 'offline'
  | 'awaiting_secret'
  | 'standby';

export type RelayErrorClass = '' | 'retryable' | 'permanent';

export interface RelayBinding {
  stream_key_id: number;
  is_enabled: boolean;
}

export interface Relay {
  id: number;
  user_id: number;
  bound_stream_key_ids: number[];
  bindings?: RelayBinding[];
  binding_enabled?: boolean;
  live_override?: boolean;
  pending_override?: boolean;
  revertible_default?: boolean;
  restore_default_to?: boolean;
  active_stream_key_id?: number | null;
  preferred_stream_key_id?: number | null;
  platform: Platform;
  name: string;
  rtmp_url: string;
  stream_secret: string;
  is_enabled: boolean;
  is_one_time: boolean;
  created_at: string;
  state: RelayState;
  dropped_frames: number;
  reconnect_count: number;
  last_error: string;
  last_error_class?: RelayErrorClass;
  retry_exhausted?: boolean;
  bytes_sent: number;
  bitrate_kbps: number;
  queue_len: number;
}

export interface BroadcastPlanTarget {
  relay_id: number;
  enabled: boolean;
  remember_default?: boolean;
}

export interface BroadcastPlanResponse {
  stream_key_id: number;
  live: boolean;
  broadcast_plan: BroadcastPlanSummary;
  relays: Relay[];
}

export interface BroadcastPlanCancelResponse {
  stream_key_id: number;
  live: boolean;
  overrides_cleared: number;
  defaults_restored: number;
  broadcast_plan: BroadcastPlanSummary;
  relays: Relay[];
}

export type WebhookKind = 'generic' | 'discord' | 'telegram';

export type WebhookEvent =
  | 'ingest.disconnected'
  | 'ingest.stalled'
  | 'relay.disconnected'
  | 'relay.retry_exhausted'
  | 'tls.reload_failed';

export const WEBHOOK_KINDS: readonly WebhookKind[] = ['generic', 'discord', 'telegram'];

export const WEBHOOK_EVENTS: readonly WebhookEvent[] = [
  'ingest.disconnected',
  'ingest.stalled',
  'relay.disconnected',
  'relay.retry_exhausted',
  'tls.reload_failed'
];

export interface Webhook {
  id: number;
  name: string;
  kind: WebhookKind;
  url: string;
  secret: string;
  has_secret: boolean;
  bot_token: string;
  chat_id: string;
  events: WebhookEvent[];
  is_enabled: boolean;
  created_at: string;
  updated_at: string;
}

export interface CreateWebhookInput {
  name: string;
  kind: WebhookKind;
  url?: string;
  secret?: string;
  bot_token?: string;
  chat_id?: string;
  events?: WebhookEvent[];
  is_enabled?: boolean;
}

export interface UpdateWebhookInput {
  name?: string;
  url?: string;
  secret?: string;
  bot_token?: string;
  chat_id?: string;
  events?: WebhookEvent[];
  is_enabled?: boolean;
  clear_secret?: boolean;
}

export type StreamState = 'live' | 'reconnecting';

export type RecordingState = 'recording' | 'limit_reached' | 'error';

export interface Recording {
  state: RecordingState;
  bytes: number;
  started_at: string;
  filename?: string;
}

export interface RecordingSettings {
  enabled: boolean;
  max_size_mb: number;
  max_total_gb: number;
  retention_days: number;
  segment_minutes: number;
  segment_size_mb: number;
  cloud_enabled: boolean;
  cloud_remote: string;
  rclone_bin: string;
  rclone_config: string;
  keep_local: boolean;
  concurrency: number;
  max_attempts: number;
  bwlimit: string;
}

export type RecordingSettingsOverrides = Partial<RecordingSettings>;

export interface RecordingSettingsStatus {
  rclone_bin: string;
  rclone_available: boolean;
  rclone_version?: string;
  rclone_error?: string;
  rclone_config?: string;
  rclone_config_exists: boolean;
  rclone_config_writable: boolean;
  record_dir: string;
  recording_active: boolean;
  cloud_active: boolean;
}

export interface RecordingSettingsView {
  settings: RecordingSettings;
  defaults: RecordingSettings;
  overrides: RecordingSettingsOverrides;
  updated_at?: string;
  status: RecordingSettingsStatus;
}

export interface RecordingDestinationTestResult {
  ok: boolean;
  message?: string;
  error?: string;
}

export interface RcloneConfigWriteResult {
  ok: boolean;
  path: string;
  bytes: number;
}

export type RcloneRemoteProvider =
  | 'gdrive'
  | 'onedrive'
  | 'dropbox'
  | 's3'
  | 'r2'
  | 's3compat'
  | 'webdav'
  | 'local';

export interface RcloneRemoteSpec {
  provider: RcloneRemoteProvider;
  remote_name?: string;
  path: string;
  config_path?: string;
  options?: Record<string, string>;
  enable_cloud?: boolean;
}

export interface RcloneRemoteTestResult {
  ok: boolean;
  message?: string;
  error?: string;
}

export type RecordingUploadState = 'pending' | 'uploading' | 'uploaded' | 'failed';

export interface RecordingUploadCounts {
  pending: number;
  uploading: number;
  uploaded: number;
  failed: number;
}

export interface RecordingUpload {
  id: number;
  stream_key_id: number;
  stream_key_title: string;
  app_name: string;
  username: string;
  filename: string;
  size_bytes: number;
  started_at: string;
  ended_at: string;
  state: RecordingUploadState;
  remote_path?: string;
  error?: string;
  attempts: number;
  uploaded_at?: string;
  local_deleted: boolean;
  created_at: string;
}

export interface RecordingUploadList {
  recordings: RecordingUpload[];
  total: number;
  limit: number;
  offset: number;
  counts: RecordingUploadCounts;
}

export interface Stream {
  id: number;
  stream_key_id: number;
  app: string;
  stream_key: string;
  title: string;
  username: string;
  user_id: number;
  remote_addr: string;
  started_at: string;
  uptime_seconds: number;
  bitrate_kbps: number;
  fps: number;
  viewers: number;
  video_codec: string;
  audio_codec: string;
  width: number;
  height: number;
  bytes_in: number;
  relays: Relay[];
  state: StreamState;
  grace_until?: string;
  recording?: Recording;
}

export interface LatencySummary {
  window_seconds: number;
  requests: number;
  errors_4xx: number;
  errors_5xx: number;
  p50_ms: number;
  p95_ms: number;
  p99_ms: number;
  avg_ms: number;
  max_ms: number;
}

export interface AccessEntry {
  id: number;
  time: string;
  method: string;
  path: string;
  query?: string;
  kind: 'api' | 'flv' | 'ws' | 'asset' | string;
  status: number;
  duration_ms: number;
  bytes: number;
  ip: string;
  user: string;
}

export interface AccessLogResponse {
  entries: AccessEntry[];
  summary: LatencySummary;
}

export type AuditResult = 'success' | 'failure';

export type AuditActorRole = 'admin' | 'user' | '';

export interface AuditLogEntry {
  id: number;
  time: string;
  actor_id: number;
  actor_username: string;
  actor_role: AuditActorRole;
  action: string;
  target_type: string;
  target_id: string;
  target_name: string;
  ip: string;
  result: AuditResult;
  status_code?: number;
  detail?: Record<string, unknown>;
}

export interface AuditLogQuery {
  limit?: number;
  offset?: number;
  action?: string;
  actor?: string;
  result?: AuditResult | '';
  target_type?: string;
  q?: string;
}

export interface AuditLogResponse {
  entries: AuditLogEntry[];
  total: number;
  limit: number;
  offset: number;
}

export const AUDIT_ACTIONS: readonly string[] = [
  'user.create',
  'user.update',
  'user.password_reset',
  'user.delete',
  'passkey.create',
  'passkey.delete',
  'stream_key.create',
  'stream_key.update',
  'stream_key.regenerate',
  'stream_key.delete',
  'stream_key.broadcast_plan',
  'stream_key.broadcast_plan_cancel',
  'relay.create',
  'relay.update',
  'relay.delete',
  'relay.bind',
  'relay.unbind',
  'relay.toggle',
  'relay.binding_toggle',
  'relay.live_toggle',
  'relay.restart',
  'relay.select_key',
  'relay.bindings_update',
  'webhook.create',
  'webhook.update',
  'webhook.delete',
  'webhook.test',
  'recording.upload_retry',
  'recording.settings_update',
  'recording.settings_test',
  'recording.rclone_config_update',
  'recording.rclone_remote_test',
  'recording.rclone_remote_configure',
  'config.import'
];

export const AUDIT_TARGET_TYPES: readonly string[] = [
  'user',
  'passkey',
  'stream_key',
  'relay',
  'webhook',
  'recording',
  'config'
];

export interface ConfigImportSectionSummary {
  added: number;
  updated: number;
  skipped: number;
}

export interface ConfigImportSections {
  users: ConfigImportSectionSummary;
  stream_keys: ConfigImportSectionSummary;
  relays: ConfigImportSectionSummary;
  bindings: ConfigImportSectionSummary;
  webhooks: ConfigImportSectionSummary;
}

export interface ConfigImportResult {
  dry_run: boolean;
  applied: boolean;
  schema_version: number;
  summary: ConfigImportSectionSummary;
  sections: ConfigImportSections;
  warnings?: string[];
}

export interface WsStatsMessage {
  type: 'stats';
  timestamp: string;
  inbound_bps: number;
  outbound_bps: number;
  streams: Stream[];
  http?: LatencySummary;
}

export interface BandwidthSample {
  timestamp: number;
  inboundMbps: number;
  outboundMbps: number;
}

export interface CreateStreamKeyInput {
  app_name?: string;
  stream_key?: string;
  title?: string;
  is_enabled?: boolean;
  record_enabled?: boolean;
  user_id?: number;
}

export interface UpdateStreamKeyInput {
  app_name?: string;
  stream_key?: string;
  title?: string;
  is_enabled?: boolean;
  record_enabled?: boolean;
}

export interface CreateRelayInput {
  platform: Platform;
  name: string;
  rtmp_url: string;
  stream_secret: string;
  is_enabled?: boolean;
  is_one_time?: boolean;
}

export interface UpdateRelayInput {
  platform?: Platform;
  name?: string;
  rtmp_url?: string;
  stream_secret?: string;
  is_enabled?: boolean;
  is_one_time?: boolean;
}

export interface CreateUserInput {
  username: string;
  password: string;
  role?: UserRole;
}

export interface UpdateUserInput {
  username?: string;
  password?: string;
  role?: UserRole;
  is_active?: boolean;
}

export interface PlatformPreset {
  id: Platform;
  defaultUrl: string;
  shortCode: string;
}

export const PLATFORM_PRESETS: readonly PlatformPreset[] = [
  {
    id: 'douyin',
    defaultUrl: 'rtmp://push-rtmp.online.douyincdn.com/third/',
    shortCode: 'DY'
  },
  {
    id: 'bilibili',
    defaultUrl: 'rtmp://live-push.bilivideo.com/live-bvc/',
    shortCode: 'B'
  },
  {
    id: 'youtube',
    defaultUrl: 'rtmp://a.rtmp.youtube.com/live2',
    shortCode: 'YT'
  },
  {
    id: 'twitch',
    defaultUrl: 'rtmp://live.twitch.tv/app',
    shortCode: 'TW'
  },
  {
    id: 'facebook',
    defaultUrl: 'rtmps://live-api-s.facebook.com:443/rtmp/',
    shortCode: 'FB'
  },
  {
    id: 'custom',
    defaultUrl: '',
    shortCode: 'RT'
  }
];

export function getPlatformLabel(platform: Platform): string {
  switch (platform) {
    case 'douyin':
      return t('platform.douyin');
    case 'bilibili':
      return t('platform.bilibili');
    case 'youtube':
      return t('platform.youtube');
    case 'twitch':
      return t('platform.twitch');
    case 'facebook':
      return t('platform.facebook');
    case 'custom':
      return t('platform.custom');
    default:
      return platform;
  }
}

export function getPlatformDefaultName(platform: Platform): string {
  switch (platform) {
    case 'douyin':
      return t('platform.douyin.defaultName');
    case 'bilibili':
      return t('platform.bilibili.defaultName');
    case 'youtube':
      return t('platform.youtube.defaultName');
    case 'twitch':
      return t('platform.twitch.defaultName');
    case 'facebook':
      return t('platform.facebook.defaultName');
    case 'custom':
      return t('platform.custom.defaultName');
    default:
      return '';
  }
}

const RELAY_STATE_STYLES: Record<RelayState, { dotClass: string; badgeClass: string }> = {
  connected: {
    dotClass: 'bg-emerald-400',
    badgeClass: 'bg-emerald-500/12 text-emerald-300 border-emerald-500/30'
  },
  connecting: {
    dotClass: 'bg-amber-400',
    badgeClass: 'bg-amber-500/12 text-amber-300 border-amber-500/30'
  },
  reconnecting: {
    dotClass: 'bg-amber-400',
    badgeClass: 'bg-amber-500/12 text-amber-300 border-amber-500/30'
  },
  error: {
    dotClass: 'bg-rose-400',
    badgeClass: 'bg-rose-500/12 text-rose-300 border-rose-500/30'
  },
  disabled: {
    dotClass: 'bg-zinc-500',
    badgeClass: 'bg-zinc-800/80 text-zinc-300 border-white/10'
  },
  offline: {
    dotClass: 'bg-zinc-400',
    badgeClass: 'bg-zinc-800/60 text-zinc-300 border-white/10'
  },
  awaiting_secret: {
    dotClass: 'bg-sky-400',
    badgeClass: 'bg-sky-500/12 text-sky-300 border-sky-500/30'
  },
  standby: {
    dotClass: 'bg-violet-400',
    badgeClass: 'bg-violet-500/12 text-violet-300 border-violet-500/30'
  }
};

export function getRelayStateMeta(state: RelayState): {
  label: string;
  dotClass: string;
  badgeClass: string;
  description: string;
} {
  const styles = RELAY_STATE_STYLES[state] ?? RELAY_STATE_STYLES.offline;
  switch (state) {
    case 'connected':
      return {
        ...styles,
        label: t('relayState.connected.label'),
        description: t('relayState.connected.desc')
      };
    case 'connecting':
      return {
        ...styles,
        label: t('relayState.connecting.label'),
        description: t('relayState.connecting.desc')
      };
    case 'reconnecting':
      return {
        ...styles,
        label: t('relayState.reconnecting.label'),
        description: t('relayState.reconnecting.desc')
      };
    case 'error':
      return {
        ...styles,
        label: t('relayState.error.label'),
        description: t('relayState.error.desc')
      };
    case 'disabled':
      return {
        ...styles,
        label: t('relayState.disabled.label'),
        description: t('relayState.disabled.desc')
      };
    case 'awaiting_secret':
      return {
        ...styles,
        label: t('relayState.awaiting_secret.label'),
        description: t('relayState.awaiting_secret.desc')
      };
    case 'standby':
      return {
        ...styles,
        label: t('relayState.standby.label'),
        description: t('relayState.standby.desc')
      };
    default:
      return {
        ...styles,
        label: t('relayState.offline.label'),
        description: t('relayState.offline.desc')
      };
  }
}

export function getWebhookKindLabel(kind: WebhookKind): string {
  switch (kind) {
    case 'generic':
      return t('webhook.kind.generic');
    case 'discord':
      return t('webhook.kind.discord');
    case 'telegram':
      return t('webhook.kind.telegram');
    default:
      return kind;
  }
}

export function getWebhookEventMeta(event: WebhookEvent): { label: string; description: string } {
  switch (event) {
    case 'ingest.disconnected':
      return {
        label: t('webhook.event.ingest.disconnected.label'),
        description: t('webhook.event.ingest.disconnected.desc')
      };
    case 'ingest.stalled':
      return {
        label: t('webhook.event.ingest.stalled.label'),
        description: t('webhook.event.ingest.stalled.desc')
      };
    case 'relay.disconnected':
      return {
        label: t('webhook.event.relay.disconnected.label'),
        description: t('webhook.event.relay.disconnected.desc')
      };
    case 'relay.retry_exhausted':
      return {
        label: t('webhook.event.relay.retry_exhausted.label'),
        description: t('webhook.event.relay.retry_exhausted.desc')
      };
    case 'tls.reload_failed':
      return {
        label: t('webhook.event.tls.reload_failed.label'),
        description: t('webhook.event.tls.reload_failed.desc')
      };
    default:
      return { label: event, description: '' };
  }
}

export function getRelayErrorClassBadge(
  relay: Pick<Relay, 'state' | 'last_error_class' | 'retry_exhausted'>
): { label: string; tone: 'error' | 'warning' } | null {
  const errorClass = relay.last_error_class ?? '';
  const retryExhausted = relay.retry_exhausted ?? false;
  if (relay.state === 'error') {
    if (errorClass === 'permanent') {
      return { label: t('relay.errorClass.permanent'), tone: 'error' };
    }
    if (errorClass === 'retryable' && retryExhausted) {
      return { label: t('relay.errorClass.retryExhausted'), tone: 'error' };
    }
    return null;
  }
  if (relay.state === 'reconnecting' && errorClass === 'retryable') {
    return { label: t('relay.errorClass.retryable'), tone: 'warning' };
  }
  return null;
}
