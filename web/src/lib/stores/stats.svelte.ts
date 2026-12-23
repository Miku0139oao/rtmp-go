import type { BandwidthSample, LatencySummary, WsStatsMessage } from '../types';
import { streamsStore } from './streams.svelte';

function isFiniteNumber(value: unknown): value is number {
  return typeof value === 'number' && Number.isFinite(value);
}

function parseLatencySummary(raw: unknown): LatencySummary | null {
  if (!raw || typeof raw !== 'object') return null;
  const candidate = raw as Record<string, unknown>;
  const {
    window_seconds,
    requests,
    errors_4xx,
    errors_5xx,
    p50_ms,
    p95_ms,
    p99_ms,
    avg_ms,
    max_ms
  } = candidate;
  if (
    !isFiniteNumber(window_seconds) ||
    !isFiniteNumber(requests) ||
    !isFiniteNumber(errors_4xx) ||
    !isFiniteNumber(errors_5xx) ||
    !isFiniteNumber(p50_ms) ||
    !isFiniteNumber(p95_ms) ||
    !isFiniteNumber(p99_ms) ||
    !isFiniteNumber(avg_ms) ||
    !isFiniteNumber(max_ms)
  ) {
    return null;
  }
  return {
    window_seconds,
    requests,
    errors_4xx,
    errors_5xx,
    p50_ms,
    p95_ms,
    p99_ms,
    avg_ms,
    max_ms
  };
}

export type WsStatus = 'disconnected' | 'connecting' | 'connected' | 'reconnecting';

const BACKOFF_STEPS_MS = [1000, 2000, 4000, 8000, 15000] as const;
const MAX_WINDOW_MS = 90_000;
const MAX_SAMPLES = 90;

function buildWsUrl(): string {
  const protocol = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
  return `${protocol}//${window.location.host}/api/v1/ws`;
}

class StatsStore {
  status = $state<WsStatus>('disconnected');
  inboundBps = $state(0);
  outboundBps = $state(0);
  samples = $state<BandwidthSample[]>([]);
  http = $state<LatencySummary | null>(null);
  lastMessageAt = $state<number | null>(null);
  clockOffsetMs = $state(0);
  reconnectAttempt = $state(0);
  nextRetrySeconds = $state(0);

  get serverNowMs(): number {
    return Date.now() + this.clockOffsetMs;
  }

  connectedRelayCount = $derived.by(() => {
    let count = 0;
    for (const stream of streamsStore.items) {
      for (const relay of stream.relays) {
        if (relay.state === 'connected') count += 1;
      }
    }
    return count;
  });

  configuredRelayCount = $derived.by(() => {
    let count = 0;
    for (const stream of streamsStore.items) {
      count += stream.relays.length;
    }
    return count;
  });

  enabledRelayCount = $derived.by(() => {
    let count = 0;
    for (const stream of streamsStore.items) {
      for (const relay of stream.relays) {
        if (relay.is_enabled) count += 1;
      }
    }
    return count;
  });

  totalViewers = $derived(
    streamsStore.items.reduce((sum, s) => sum + (Number.isFinite(s.viewers) ? s.viewers : 0), 0)
  );

  totalDroppedFrames = $derived.by(() => {
    let total = 0;
    for (const stream of streamsStore.items) {
      for (const relay of stream.relays) {
        total += Number.isFinite(relay.dropped_frames) ? relay.dropped_frames : 0;
      }
    }
    return total;
  });

  errorRelayCount = $derived.by(() => {
    let count = 0;
    for (const stream of streamsStore.items) {
      for (const relay of stream.relays) {
        if (relay.state === 'error' || relay.state === 'reconnecting') count += 1;
      }
    }
    return count;
  });

  private socket: WebSocket | null = null;
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  private countdownTimer: ReturnType<typeof setInterval> | null = null;
  private active = false;

  start(): void {
    if (this.active || typeof window === 'undefined') return;
    this.active = true;
    this.connect();
  }

  stop(): void {
    this.active = false;
    this.clearTimers();
    if (this.socket) {
      const sock = this.socket;
      this.socket = null;
      sock.onopen = null;
      sock.onmessage = null;
      sock.onerror = null;
      sock.onclose = null;
      sock.close();
    }
    this.status = 'disconnected';
    this.reconnectAttempt = 0;
    this.nextRetrySeconds = 0;
  }

  reset(): void {
    this.stop();
    this.inboundBps = 0;
    this.outboundBps = 0;
    this.samples = [];
    this.http = null;
    this.lastMessageAt = null;
    this.clockOffsetMs = 0;
  }

  retryNow(): void {
    if (!this.active) return;
    this.clearTimers();
    this.reconnectAttempt = 0;
    this.nextRetrySeconds = 0;
    this.connect();
  }

  private clearTimers(): void {
    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    if (this.countdownTimer) {
      clearInterval(this.countdownTimer);
      this.countdownTimer = null;
    }
  }

  private connect(): void {
    if (!this.active || typeof window === 'undefined') return;
    if (this.socket && (this.socket.readyState === WebSocket.OPEN || this.socket.readyState === WebSocket.CONNECTING)) {
      return;
    }

    this.status = this.reconnectAttempt > 0 ? 'reconnecting' : 'connecting';

    let ws: WebSocket;
    try {
      ws = new WebSocket(buildWsUrl());
    } catch {
      this.scheduleReconnect();
      return;
    }

    this.socket = ws;

    ws.onopen = () => {
      if (this.socket !== ws || !this.active) return;
      this.status = 'connected';
      this.reconnectAttempt = 0;
      this.nextRetrySeconds = 0;
      this.clearTimers();
    };

    ws.onmessage = (event) => {
      if (this.socket !== ws || !this.active) return;
      if (typeof event.data !== 'string') return;
      let msg: Partial<WsStatsMessage>;
      try {
        msg = JSON.parse(event.data) as Partial<WsStatsMessage>;
      } catch {
        return;
      }
      if (msg.type !== 'stats') return;

      const receivedAt = Date.now();
      const parsedTs = msg.timestamp ? Date.parse(msg.timestamp) : Number.NaN;
      const hasServerTimestamp = !Number.isNaN(parsedTs);
      const sampleTime = hasServerTimestamp ? parsedTs : receivedAt;
      const inboundBps = typeof msg.inbound_bps === 'number' && Number.isFinite(msg.inbound_bps) ? msg.inbound_bps : 0;
      const outboundBps = typeof msg.outbound_bps === 'number' && Number.isFinite(msg.outbound_bps) ? msg.outbound_bps : 0;

      this.inboundBps = Math.max(0, inboundBps);
      this.outboundBps = Math.max(0, outboundBps);
      this.lastMessageAt = sampleTime;
      if (hasServerTimestamp) {
        this.clockOffsetMs = sampleTime - receivedAt;
      }

      const cutoff = sampleTime - MAX_WINDOW_MS;
      const nextPoint: BandwidthSample = {
        timestamp: sampleTime,
        inboundMbps: this.inboundBps / 1_000_000,
        outboundMbps: this.outboundBps / 1_000_000
      };
      const filtered = this.samples.filter((s) => s.timestamp >= cutoff);
      this.samples = [...filtered, nextPoint].slice(-MAX_SAMPLES);

      if (Array.isArray(msg.streams)) {
        streamsStore.applySnapshot(msg.streams);
      }

      const nextHttp = parseLatencySummary(msg.http);
      if (nextHttp) {
        this.http = nextHttp;
      }
    };

    ws.onerror = () => {
      // onclose will handle scheduling reconnect
    };

    ws.onclose = () => {
      if (this.socket === ws) {
        this.socket = null;
      }
      if (!this.active) return;
      this.scheduleReconnect();
    };
  }

  private scheduleReconnect(): void {
    this.clearTimers();
    const delayMs = BACKOFF_STEPS_MS[Math.min(this.reconnectAttempt, BACKOFF_STEPS_MS.length - 1)];
    this.reconnectAttempt += 1;
    this.status = 'reconnecting';
    this.nextRetrySeconds = Math.ceil(delayMs / 1000);

    this.countdownTimer = setInterval(() => {
      if (this.nextRetrySeconds > 1) {
        this.nextRetrySeconds -= 1;
      }
    }, 1000);

    this.reconnectTimer = setTimeout(() => {
      this.clearTimers();
      this.connect();
    }, delayMs);
  }
}

export const statsStore = new StatsStore();
