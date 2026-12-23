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
}

export interface StreamKey {
  id: number;
  user_id: number;
  username: string;
  app_name: string;
  stream_key: string;
  title: string;
  is_enabled: boolean;
  created_at: string;
  is_live: boolean;
  relay_count: number;
  enabled_relay_count: number;
}

export type Platform = 'douyin' | 'bilibili' | 'youtube' | 'twitch' | 'facebook' | 'custom';

export type RelayState =
  | 'connected'
  | 'connecting'
  | 'reconnecting'
  | 'error'
  | 'disabled'
  | 'offline'
  | 'awaiting_secret';

export interface Relay {
  id: number;
  user_id: number;
  bound_stream_key_ids: number[];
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
  bytes_sent: number;
  bitrate_kbps: number;
  queue_len: number;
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
  user_id?: number;
}

export interface UpdateStreamKeyInput {
  app_name?: string;
  stream_key?: string;
  title?: string;
  is_enabled?: boolean;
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
    default:
      return {
        ...styles,
        label: t('relayState.offline.label'),
        description: t('relayState.offline.desc')
      };
  }
}
