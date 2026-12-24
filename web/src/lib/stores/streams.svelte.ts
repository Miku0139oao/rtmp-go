import { api, ApiError } from '../api';
import { t } from '../i18n/index.svelte';
import type { Relay, Stream } from '../types';

class StreamsStore {
  items = $state<Stream[]>([]);
  loading = $state(false);
  loaded = $state(false);
  error = $state<string | null>(null);
  lastUpdatedAt = $state<number | null>(null);

  // Generation incremented on reset() so responses from a previous session are
  // discarded instead of repopulating the store after logout or user switch.
  private generation = 0;
  // snapshotVersion is incremented whenever a WebSocket snapshot is applied.
  // A REST fetch started before that snapshot carries older data and is dropped.
  private snapshotVersion = 0;
  // fetchSeq guards overlapping REST fetches so an earlier response cannot
  // overwrite a newer fetch's state or clear its loading indicator.
  private fetchSeq = 0;

  async fetch(): Promise<void> {
    const seq = ++this.fetchSeq;
    const gen = this.generation;
    const snapAtStart = this.snapshotVersion;
    this.loading = true;
    this.error = null;
    try {
      const res = await api.listStreams();
      if (
        seq !== this.fetchSeq ||
        gen !== this.generation ||
        snapAtStart !== this.snapshotVersion
      ) {
        return;
      }
      this.items = Array.isArray(res.streams) ? res.streams : [];
      this.loaded = true;
      this.lastUpdatedAt = Date.now();
    } catch (err) {
      if (
        seq !== this.fetchSeq ||
        gen !== this.generation ||
        snapAtStart !== this.snapshotVersion
      ) {
        return;
      }
      if (err instanceof ApiError && err.status === 401) return;
      this.error = err instanceof Error ? err.message : t('errors.loadStreamsFailed');
    } finally {
      if (seq === this.fetchSeq && gen === this.generation) {
        this.loading = false;
      }
    }
  }

  applySnapshot(streams: Stream[]): void {
    this.snapshotVersion += 1;
    this.items = Array.isArray(streams) ? streams : [];
    this.loaded = true;
    this.loading = false;
    this.error = null;
    this.lastUpdatedAt = Date.now();
  }

  updateStreamRelay(streamKeyId: number, updated: Relay): void {
    this.items = this.items.map((stream) => {
      if (stream.stream_key_id !== streamKeyId) return stream;
      if (!stream.relays.some((r) => r.id === updated.id)) return stream;
      const relays = stream.relays.map((r) => (r.id === updated.id ? { ...updated } : r));
      return { ...stream, relays };
    });
  }

  updateStreamRelays(streamKeyId: number, relays: Relay[]): void {
    this.items = this.items.map((stream) => {
      if (stream.stream_key_id !== streamKeyId) return stream;
      return { ...stream, relays: relays.map((r) => ({ ...r })) };
    });
  }

  updateRelay(updated: Relay): void {
    const hasActiveOwner =
      typeof updated.active_stream_key_id === 'number' &&
      updated.is_enabled &&
      updated.state !== 'disabled' &&
      updated.state !== 'awaiting_secret' &&
      updated.state !== 'offline';
    const zeroRuntime = {
      dropped_frames: 0,
      reconnect_count: 0,
      last_error: '',
      last_error_class: '' as const,
      retry_exhausted: false,
      bytes_sent: 0,
      bitrate_kbps: 0,
      queue_len: 0
    };
    this.items = this.items.map((stream) => {
      if (!stream.relays.some((r) => r.id === updated.id)) return stream;
      const binding = Array.isArray(updated.bindings)
        ? updated.bindings.find((b) => b.stream_key_id === stream.stream_key_id)
        : undefined;
      const relays = stream.relays.map((r) => {
        if (r.id !== updated.id) return r;
        const bindingEnabled = binding
          ? binding.is_enabled
          : typeof r.binding_enabled === 'boolean'
            ? r.binding_enabled
            : true;
        const liveOverride = typeof r.live_override === 'boolean' ? r.live_override : undefined;
        const effectiveOn = liveOverride !== undefined ? liveOverride : bindingEnabled;

        const base: Relay = {
          ...r,
          ...updated,
          binding_enabled: bindingEnabled
        };
        if (liveOverride !== undefined) {
          base.live_override = liveOverride;
        } else {
          delete base.live_override;
        }
        delete base.pending_override;

        if (!updated.is_enabled || !effectiveOn) {
          return {
            ...base,
            state: 'disabled' as const,
            ...zeroRuntime
          };
        }
        if (
          updated.state === 'awaiting_secret' ||
          (updated.is_one_time && updated.stream_secret === '')
        ) {
          return {
            ...base,
            state: 'awaiting_secret' as const,
            ...zeroRuntime
          };
        }
        if (hasActiveOwner && stream.stream_key_id !== updated.active_stream_key_id) {
          return {
            ...base,
            state: 'standby' as const,
            ...zeroRuntime
          };
        }
        if (updated.state === 'disabled') {
          // Target-level state is authoritative: if it reports disabled while
          // this row's local switch state still looks enabled, the override
          // changed elsewhere and the next WS snapshot will carry the exact
          // per-key state. Never invent a 'connecting' state from stale local
          // switch data.
          return {
            ...base,
            state: 'disabled' as const,
            active_stream_key_id: null,
            ...zeroRuntime
          };
        }
        return base;
      });
      return { ...stream, relays };
    });
  }

  removeStream(id: number): void {
    this.items = this.items.filter((s) => s.id !== id);
  }

  async kick(id: number): Promise<void> {
    await api.kickStream(id);
    this.removeStream(id);
  }

  reset(): void {
    this.generation += 1;
    this.snapshotVersion += 1;
    this.items = [];
    this.loading = false;
    this.loaded = false;
    this.error = null;
    this.lastUpdatedAt = null;
  }
}

export const streamsStore = new StreamsStore();
