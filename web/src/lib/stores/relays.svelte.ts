import { api } from '../api';
import type { Relay } from '../types';
import { streamsStore } from './streams.svelte';

class RelaysStore {
  pendingToggleIds = $state<Record<number, boolean>>({});
  pendingRestartIds = $state<Record<number, boolean>>({});

  isToggling(id: number): boolean {
    return Boolean(this.pendingToggleIds[id]);
  }

  isRestarting(id: number): boolean {
    return Boolean(this.pendingRestartIds[id]);
  }

  async toggle(id: number, enabled?: boolean): Promise<Relay> {
    this.pendingToggleIds = { ...this.pendingToggleIds, [id]: true };
    try {
      const res = await api.toggleRelay(id, enabled);
      streamsStore.updateRelay(res.relay);
      return res.relay;
    } finally {
      const next = { ...this.pendingToggleIds };
      delete next[id];
      this.pendingToggleIds = next;
    }
  }

  async restart(id: number): Promise<{ ok: boolean; restarted: boolean }> {
    this.pendingRestartIds = { ...this.pendingRestartIds, [id]: true };
    try {
      return await api.restartRelay(id);
    } finally {
      const next = { ...this.pendingRestartIds };
      delete next[id];
      this.pendingRestartIds = next;
    }
  }

  async revealSecret(id: number): Promise<string> {
    const res = await api.getRelaySecret(id);
    return res.stream_secret;
  }
}

export const relaysStore = new RelaysStore();
