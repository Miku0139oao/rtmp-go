import { getIntlLocale, t, tPlural } from './i18n/index.svelte';
import type { ServerInfo } from './types';

export function formatMbps(bps: number): string {
  const mbps = Math.max(0, bps) / 1_000_000;
  return mbps.toFixed(2);
}

export function formatKbpsAsMbps(kbps: number): string {
  const mbps = Math.max(0, kbps) / 1000;
  return `${mbps.toFixed(2)} Mbps`;
}

export function formatBitrate(kbps: number): string {
  const safe = Math.max(0, kbps);
  if (safe >= 1000) {
    return `${(safe / 1000).toFixed(2)} Mbps`;
  }
  return `${Math.round(safe)} kbps`;
}

export function formatBytes(bytes: number): string {
  const safe = Math.max(0, bytes);
  if (safe < 1024) return `${safe} B`;
  const units = ['KB', 'MB', 'GB', 'TB'];
  let val = safe / 1024;
  let idx = 0;
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024;
    idx += 1;
  }
  return `${val.toFixed(val >= 100 ? 0 : val >= 10 ? 1 : 2)} ${units[idx]}`;
}

export function formatLatencyMs(ms: number): string {
  if (!Number.isFinite(ms)) return '—';
  const safe = Math.max(0, ms);
  if (safe < 1000) {
    return `${safe.toFixed(1)} ms`;
  }
  return `${(safe / 1000).toFixed(2)} s`;
}

export function formatUptime(seconds: number): string {
  const total = Math.max(0, Math.floor(seconds));
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = total % 60;
  if (h > 0) {
    return `${h}h ${String(m).padStart(2, '0')}m ${String(s).padStart(2, '0')}s`;
  }
  if (m > 0) {
    return `${m}m ${String(s).padStart(2, '0')}s`;
  }
  return `${s}s`;
}

export function formatUptimeClock(seconds: number): string {
  const total = Math.max(0, Math.floor(seconds));
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = total % 60;
  return `${String(h).padStart(2, '0')}:${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}`;
}

export function computeUptimeSeconds(startedAt: string, nowMs: number, fallback = 0): number {
  const parsed = Date.parse(startedAt);
  if (Number.isNaN(parsed)) return Math.max(0, fallback);
  return Math.max(0, Math.floor((nowMs - parsed) / 1000));
}

export function computeGraceRemainingSeconds(
  graceUntil: string | undefined,
  nowMs: number
): number | null {
  if (!graceUntil) return null;
  const parsed = Date.parse(graceUntil);
  if (Number.isNaN(parsed)) return null;
  const remainingMs = parsed - nowMs;
  if (remainingMs <= 0) return null;
  return Math.ceil(remainingMs / 1000);
}

export function formatDateTime(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return '—';
  return new Intl.DateTimeFormat(getIntlLocale(), {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hourCycle: 'h23'
  }).format(date);
}

export function formatShortTime(ts: number): string {
  const date = new Date(ts);
  return new Intl.DateTimeFormat(getIntlLocale(), {
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hourCycle: 'h23'
  }).format(date);
}

export function maskSecret(value: string): string {
  if (!value) return t('common.notSet');
  if (value.includes('•')) return value;
  const tail = value.slice(-4);
  return `${'•'.repeat(Math.min(8, Math.max(4, value.length - 4)))}${tail}`;
}

export function generateStreamKey(): string {
  const bytes = new Uint8Array(12);
  crypto.getRandomValues(bytes);
  let hex = '';
  for (const byte of bytes) {
    hex += byte.toString(16).padStart(2, '0');
  }
  return `sk_${hex}`;
}

export function buildServerUrls(
  info: ServerInfo,
  appName = 'live'
): { rtmp: string | null; rtmps: string | null; domain: string } {
  const rawDomain = info.public_domain.trim();
  const domain = rawDomain || (typeof window !== 'undefined' ? window.location.hostname : 'localhost');
  const safeApp = appName.trim() || 'live';
  const rtmp = info.rtmp_enabled ? `rtmp://${domain}:${info.rtmp_port}/${safeApp}` : null;
  const rtmpsHost = info.rtmps_public_host?.trim() || domain;
  const rtmpsPort = info.rtmps_public_port || info.rtmps_port;
  const rtmps = info.rtmps_enabled ? `rtmps://${rtmpsHost}:${rtmpsPort}/${safeApp}` : null;
  return { rtmp, rtmps, domain };
}

export function buildFlvPreviewUrl(app: string, streamKey: string): string {
  const path = `/live/${encodeURIComponent(app)}/${encodeURIComponent(streamKey)}.flv`;
  // mpegts.js with enableWorker fetches from a blob: worker, where relative
  // URLs cannot be resolved. Always hand it an absolute same-origin URL so the
  // session cookie is sent along with the request.
  if (typeof window !== 'undefined' && window.location?.origin) {
    return `${window.location.origin}${path}`;
  }
  return path;
}

export function validateRtmpUrl(url: string): string | null {
  const trimmed = url.trim();
  if (!trimmed) return t('validation.rtmpUrlRequired');
  if (!/^rtmps?:\/\//i.test(trimmed)) {
    return t('validation.rtmpUrlProtocol');
  }
  const rest = trimmed.replace(/^rtmps?:\/\//i, '');
  const hostPart = rest.split('/')[0] ?? '';
  const host = hostPart.replace(/:\d+$/, '').trim();
  if (!host || /\s/.test(trimmed)) {
    return t('validation.rtmpUrlHost');
  }
  return null;
}

export function validateUsername(username: string): string | null {
  const trimmed = username.trim();
  if (trimmed.length < 3 || trimmed.length > 32) {
    return t('validation.usernameLength');
  }
  if (!/^[A-Za-z0-9_.-]+$/.test(trimmed)) {
    return t('validation.usernameChars');
  }
  return null;
}

export function validatePassword(password: string): string | null {
  if (password.length < 8) {
    return t('validation.passwordLength');
  }
  return null;
}

export function validateAppName(appName: string): string | null {
  const trimmed = appName.trim();
  if (!trimmed) return t('validation.appNameRequired');
  if (!/^[A-Za-z0-9_.-]+$/.test(trimmed)) {
    return t('validation.appNameChars');
  }
  return null;
}

export function validateWebhookUrl(url: string): string | null {
  const trimmed = url.trim();
  if (!trimmed) return t('validation.webhookUrlRequired');
  if (!/^https?:\/\//i.test(trimmed)) {
    return t('validation.webhookUrlProtocol');
  }
  if (/\s/.test(trimmed)) {
    return t('validation.webhookUrlInvalid');
  }
  try {
    const parsed = new URL(trimmed);
    if (!parsed.hostname) return t('validation.webhookUrlInvalid');
  } catch {
    return t('validation.webhookUrlInvalid');
  }
  return null;
}

export function formatCancelPlanResult(
  cleared: number,
  restored: number,
  key: string
): { message: string; noop: boolean } {
  if (cleared <= 0 && restored <= 0) {
    return { message: t('plan.toastCancelledNoChanges', { key }), noop: true };
  }
  const parts: string[] = [];
  if (cleared > 0) {
    parts.push(
      tPlural(cleared, 'plan.toastClearedOverrides_one', 'plan.toastClearedOverrides_other')
    );
  }
  if (restored > 0) {
    parts.push(
      tPlural(restored, 'plan.toastRestoredDefaults_one', 'plan.toastRestoredDefaults_other')
    );
  }
  return {
    message: t('plan.toastCancelled', {
      key,
      detail: parts.join(t('plan.summaryCountsSeparator'))
    }),
    noop: false
  };
}

export function relayErrorHint(lastError: string | null | undefined): string | null {
  if (typeof lastError !== 'string' || !lastError.trim()) return null;
  if (/publish start|publish rejected|publish error|stream key may be/i.test(lastError)) {
    return t('relay.errorHint.publishRejected');
  }
  return null;
}

export async function copyTextToClipboard(text: string): Promise<boolean> {
  if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // Fallback below
    }
  }
  if (typeof document === 'undefined') return false;
  const textarea = document.createElement('textarea');
  textarea.value = text;
  textarea.setAttribute('readonly', 'true');
  textarea.style.position = 'fixed';
  textarea.style.opacity = '0';
  textarea.style.pointerEvents = 'none';
  document.body.appendChild(textarea);
  textarea.select();
  let ok = false;
  try {
    ok = document.execCommand('copy');
  } catch {
    ok = false;
  } finally {
    document.body.removeChild(textarea);
  }
  return ok;
}
