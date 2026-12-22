import { api, ApiError } from '../api';
import type { Relay, Stream } from '../types';

class StreamsStore {
  items = $state<Stream[]>([]);
  loading = $state(false);
  loaded = $state(false);
  error = $state<string | null>(null);
  lastUpdatedAt = $state<number | null>(null);

  async fetch(): Promise<void> {
    if (!this.loaded) {
      this.loading = true;
    }
    this.error = null;
    try {
      const res = await api.listStreams();
      this.items = Array.isArray(res.streams) ? res.streams : [];
      this.loaded = true;
      this.lastUpdatedAt = Date.now();
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) return;
      this.error = err instanceof Error ? err.message : '無法載入串流狀態';
    } finally {
      this.loading = false;
    }
  }

  applySnapshot(streams: Stream[]): void {
    this.items = Array.isArray(streams) ? streams : [];
    this.loaded = true;
    this.loading = false;
    this.error = null;
    this.lastUpdatedAt = Date.now();
  }

  updateRelay(updated: Relay): void {
    this.items = this.items.map((stream) => {
      if (stream.stream_key_id !== updated.stream_key_id) return stream;
      const relays = stream.relays.map((r) => (r.id === updated.id ? { ...r, ...updated } : r));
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
    this.items = [];
    this.loading = false;
    this.loaded = false;
    this.error = null;
    this.lastUpdatedAt = null;
  }
}

export const streamsStore = new StreamsStore();
