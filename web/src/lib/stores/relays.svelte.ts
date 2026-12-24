import { api } from '../api';
import type {
  BroadcastPlanCancelResponse,
  BroadcastPlanResponse,
  BroadcastPlanTarget,
  Relay
} from '../types';
import { streamsStore } from './streams.svelte';
import { toast } from './toast.svelte';

export function planToastKey(streamKeyId: number): string {
  return `plan:${streamKeyId}`;
}

class RelaysStore {
  pendingToggleIds = $state<Record<number, boolean>>({});
  pendingRestartIds = $state<Record<number, boolean>>({});
  pendingCandidateIds = $state<Record<number, boolean>>({});
  pendingBindingIds = $state<Record<string, boolean>>({});
  pendingLiveOverrideIds = $state<Record<string, boolean>>({});
  pendingBroadcastPlanIds = $state<Record<number, boolean>>({});
  pendingCancelPlanIds = $state<Record<number, boolean>>({});
  // Incremented whenever a broadcast setup is applied or cancelled anywhere in
  // the app, so pages with their own copy of stream keys / per-key relays
  // (Active Streams, Relay Targets) can reload even when the action came from
  // a toast or wizard whose own page has since been unmounted.
  planVersion = $state(0);
  // Per-key revision counter so a persistent undo toast can tell when its key
  // was modified elsewhere after the toast was created.
  planRevision = $state<Record<number, number>>({});

  private bindingKey(relayId: number, streamKeyId: number): string {
    return `${relayId}:${streamKeyId}`;
  }

  private liveOverrideKey(streamKeyId: number, relayId: number): string {
    return `${streamKeyId}:${relayId}`;
  }

  isToggling(id: number): boolean {
    return Boolean(this.pendingToggleIds[id]);
  }

  isRestarting(id: number): boolean {
    return Boolean(this.pendingRestartIds[id]);
  }

  isSettingCandidate(id: number): boolean {
    return Boolean(this.pendingCandidateIds[id]);
  }

  isSettingBinding(relayId: number, streamKeyId: number): boolean {
    return Boolean(this.pendingBindingIds[this.bindingKey(relayId, streamKeyId)]);
  }

  isSettingLiveOverride(streamKeyId: number, relayId: number): boolean {
    return Boolean(this.pendingLiveOverrideIds[this.liveOverrideKey(streamKeyId, relayId)]);
  }

  isSettingBroadcastPlan(streamKeyId: number): boolean {
    return Boolean(this.pendingBroadcastPlanIds[streamKeyId]);
  }

  isCancellingPlan(streamKeyId: number): boolean {
    return Boolean(this.pendingCancelPlanIds[streamKeyId]);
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

  async setCandidate(id: number, streamKeyId: number | null): Promise<Relay> {
    this.pendingCandidateIds = { ...this.pendingCandidateIds, [id]: true };
    try {
      const res = await api.setRelayCandidate(id, streamKeyId);
      streamsStore.updateRelay(res.relay);
      return res.relay;
    } finally {
      const next = { ...this.pendingCandidateIds };
      delete next[id];
      this.pendingCandidateIds = next;
    }
  }

  async setBindingEnabled(relayId: number, streamKeyId: number, enabled: boolean): Promise<Relay> {
    const key = this.bindingKey(relayId, streamKeyId);
    this.pendingBindingIds = { ...this.pendingBindingIds, [key]: true };
    try {
      const res = await api.setRelayBindingEnabled(relayId, streamKeyId, enabled);
      streamsStore.updateRelay(res.relay);
      return res.relay;
    } finally {
      const next = { ...this.pendingBindingIds };
      delete next[key];
      this.pendingBindingIds = next;
    }
  }

  async setLiveOverride(
    streamKeyId: number,
    relayId: number,
    enabled: boolean | null
  ): Promise<Relay> {
    const key = this.liveOverrideKey(streamKeyId, relayId);
    this.pendingLiveOverrideIds = { ...this.pendingLiveOverrideIds, [key]: true };
    try {
      const res = await api.setRelayLiveOverride(streamKeyId, relayId, enabled);
      streamsStore.updateStreamRelay(streamKeyId, res.relay);
      return res.relay;
    } finally {
      const next = { ...this.pendingLiveOverrideIds };
      delete next[key];
      this.pendingLiveOverrideIds = next;
    }
  }

  async setBroadcastPlan(
    streamKeyId: number,
    targets: BroadcastPlanTarget[]
  ): Promise<BroadcastPlanResponse> {
    this.pendingBroadcastPlanIds = { ...this.pendingBroadcastPlanIds, [streamKeyId]: true };
    try {
      const res = await api.setBroadcastPlan(streamKeyId, targets);
      this.planVersion++;
      this.planRevision = {
        ...this.planRevision,
        [streamKeyId]: (this.planRevision[streamKeyId] ?? 0) + 1
      };
      if (res.live) {
        streamsStore.updateStreamRelays(res.stream_key_id, res.relays);
      }
      return res;
    } finally {
      const next = { ...this.pendingBroadcastPlanIds };
      delete next[streamKeyId];
      this.pendingBroadcastPlanIds = next;
    }
  }

  async cancelBroadcastPlan(streamKeyId: number): Promise<BroadcastPlanCancelResponse> {
    this.pendingCancelPlanIds = { ...this.pendingCancelPlanIds, [streamKeyId]: true };
    try {
      const res = await api.cancelBroadcastPlan(streamKeyId);
      this.planVersion++;
      this.planRevision = {
        ...this.planRevision,
        [streamKeyId]: (this.planRevision[streamKeyId] ?? 0) + 1
      };
      if (res.live) {
        streamsStore.updateStreamRelays(res.stream_key_id, res.relays);
      }
      toast.dismissByKey(planToastKey(streamKeyId));
      return res;
    } finally {
      const next = { ...this.pendingCancelPlanIds };
      delete next[streamKeyId];
      this.pendingCancelPlanIds = next;
    }
  }

  async revealSecret(id: number): Promise<string> {
    const res = await api.getRelaySecret(id);
    return res.stream_secret;
  }
}

export const relaysStore = new RelaysStore();
