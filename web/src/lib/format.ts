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

export function formatDateTime(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return '—';
  return new Intl.DateTimeFormat('zh-TW', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hour12: false
  }).format(date);
}

export function formatShortTime(ts: number): string {
  const date = new Date(ts);
  return new Intl.DateTimeFormat('zh-TW', {
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hour12: false
  }).format(date);
}

export function maskSecret(value: string): string {
  if (!value) return '未設定';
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
  const rtmps = info.rtmps_enabled ? `rtmps://${domain}:${info.rtmps_port}/${safeApp}` : null;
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
  if (!trimmed) return '請輸入 RTMP(S) 伺服器位址';
  if (!/^rtmps?:\/\//i.test(trimmed)) {
    return '位址必須以 rtmp:// 或 rtmps:// 開頭';
  }
  const rest = trimmed.replace(/^rtmps?:\/\//i, '');
  const hostPart = rest.split('/')[0] ?? '';
  const host = hostPart.replace(/:\d+$/, '').trim();
  if (!host || /\s/.test(trimmed)) {
    return '請輸入有效的伺服器主機名稱（不可包含空白）';
  }
  return null;
}

export function validateUsername(username: string): string | null {
  const trimmed = username.trim();
  if (trimmed.length < 3 || trimmed.length > 32) {
    return '帳號長度需介於 3 到 32 個字元';
  }
  if (!/^[A-Za-z0-9_.-]+$/.test(trimmed)) {
    return '僅允許英數字及 _ . - 字元';
  }
  return null;
}

export function validatePassword(password: string): string | null {
  if (password.length < 8) {
    return '密碼長度至少需 8 個字元';
  }
  return null;
}

export function validateAppName(appName: string): string | null {
  const trimmed = appName.trim();
  if (!trimmed) return '請輸入 App 名稱（例如 live）';
  if (!/^[A-Za-z0-9_.-]+$/.test(trimmed)) {
    return 'App 名稱僅允許英數字及 _ . -';
  }
  return null;
}

export function relayErrorHint(lastError: string | null | undefined): string | null {
  if (typeof lastError !== 'string' || !lastError.trim()) return null;
  if (/publish start|publish rejected|publish error|stream key may be/i.test(lastError)) {
    return '平台拒絕了這次推流連線：串流碼可能已失效、過期，或正被其他程式使用。Facebook 等平台每次開播可能換發新串流碼，請更新串流碼（可開啟「一次性串流」讓它在每次串流結束後自動清空）。';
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
