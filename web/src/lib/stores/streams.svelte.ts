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

  async fetch(): Promise<void> {
    const gen = this.generation;
    const snapAtStart = this.snapshotVersion;
    this.loading = true;
    this.error = null;
    try {
      const res = await api.listStreams();
      if (gen !== this.generation || snapAtStart !== this.snapshotVersion) return;
      this.items = Array.isArray(res.streams) ? res.streams : [];
      this.loaded = true;
      this.lastUpdatedAt = Date.now();
    } catch (err) {
      if (gen !== this.generation || snapAtStart !== this.snapshotVersion) return;
      if (err instanceof ApiError && err.status === 401) return;
      this.error = err instanceof Error ? err.message : t('errors.loadStreamsFailed');
    } finally {
      if (gen === this.generation) {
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

  updateRelay(updated: Relay): void {
    const hasActiveOwner =
      typeof updated.active_stream_key_id === 'number' &&
      updated.is_enabled &&
      updated.state !== 'disabled' &&
      updated.state !== 'awaiting_secret' &&
      updated.state !== 'offline';
    this.items = this.items.map((stream) => {
      if (!stream.relays.some((r) => r.id === updated.id)) return stream;
      const isStandbyForStream = hasActiveOwner && stream.stream_key_id !== updated.active_stream_key_id;
      const relays = stream.relays.map((r) => {
        if (r.id !== updated.id) return r;
        if (isStandbyForStream) {
          return {
            ...r,
            ...updated,
            state: 'standby' as const,
            dropped_frames: 0,
            reconnect_count: 0,
            last_error: '',
            last_error_class: '' as const,
            retry_exhausted: false,
            bytes_sent: 0,
            bitrate_kbps: 0,
            queue_len: 0
          };
        }
        return { ...r, ...updated };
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
