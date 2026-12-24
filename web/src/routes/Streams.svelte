<script lang="ts">
  import { onMount, tick, untrack } from 'svelte';
  import { api, ApiError } from '../lib/api';
  import {
    clearedPlanSummary,
    formatSetupSummaryCounts,
    getPlanSummary,
    hasScheduledPlan,
    notifyCancelPlanResult,
    revertibleRelays,
    streamKeyLabel as formatKeyLabel
  } from '../lib/broadcastPlan';
  import BroadcastWizard from '../lib/components/BroadcastWizard.svelte';
  import CancelPlanButton from '../lib/components/CancelPlanButton.svelte';
  import Card from '../lib/components/Card.svelte';
  import ConfirmDialog from '../lib/components/ConfirmDialog.svelte';
  import FlvPlayer from '../lib/components/FlvPlayer.svelte';
  import Icon from '../lib/components/Icon.svelte';
  import Modal from '../lib/components/Modal.svelte';
  import PlatformBadge from '../lib/components/PlatformBadge.svelte';
  import PlatformIcon from '../lib/components/PlatformIcon.svelte';
  import StatusBadge from '../lib/components/StatusBadge.svelte';
  import {
    computeGraceRemainingSeconds,
    computeUptimeSeconds,
    formatBitrate,
    formatBytes,
    formatUptime,
    maskSecret,
    relayErrorHint
  } from '../lib/format';
  import { t, tPlural } from '../lib/i18n/index.svelte';
  import { authStore } from '../lib/stores/auth.svelte';
  import { relaysStore } from '../lib/stores/relays.svelte';
  import { router } from '../lib/stores/router.svelte';
  import { statsStore } from '../lib/stores/stats.svelte';
  import { streamsStore } from '../lib/stores/streams.svelte';
  import { toast } from '../lib/stores/toast.svelte';
  import {
    getRelayErrorClassBadge,
    type Relay,
    type Stream,
    type StreamKey
  } from '../lib/types';

  type SharedRelayRestartConfirm = {
    stream: Stream;
    relay: Relay;
    otherLiveIds: number[];
  };

  let nowMs = $state(statsStore.serverNowMs);
  let previewStream = $state<Stream | null>(null);
  let kickTarget = $state<Stream | null>(null);
  let kicking = $state(false);
  let sharedRelayConfirm = $state<SharedRelayRestartConfirm | null>(null);
  let collapsedIds = $state<Record<number, boolean>>({});
  let wizardOpen = $state(false);
  let wizardKeyId = $state<number | null>(null);
  // Set when the wizard is opened from a scheduled card's edit button; if the
  // applied plan clears the setup, the card (and that button) disappears after
  // the refresh, so focus is moved to a stable element instead of <body>.
  let focusAfterWizardRefresh = false;

  // Offline keys with scheduled broadcast setups
  let streamKeys = $state<StreamKey[]>([]);
  let streamKeysLoading = $state(false);
  let streamKeysError = $state<string | null>(null);
  let scheduledRelays = $state<Record<number, Relay[]>>({});
  let scheduledRelaysLoading = $state<Record<number, boolean>>({});
  let scheduledRelaysError = $state<Record<number, boolean>>({});
  let streamKeysSeq = 0;
  let scheduledRelaysSeq = 0;
  let destroyed = false;

  const sharedConfirmBusy = $derived(
    sharedRelayConfirm ? relaysStore.isRestarting(sharedRelayConfirm.relay.id) : false
  );

  const liveStreamKeyIds = $derived(new Set(streamsStore.items.map((s) => s.stream_key_id)));

  const scheduledKeys = $derived(
    streamKeys.filter((k) => {
      if (liveStreamKeyIds.has(k.id) || k.is_live) return false;
      return hasScheduledPlan(getPlanSummary(k));
    })
  );

  async function loadScheduledRelays(targetKeys: StreamKey[]) {
    if (destroyed) return;
    const seq = ++scheduledRelaysSeq;
    const validIds = new Set(targetKeys.map((k) => k.id));

    // Drop stale entries for keys no longer in the scheduled list
    const prunedRelays: Record<number, Relay[]> = {};
    const prunedErrors: Record<number, boolean> = {};
    for (const keyIdStr of Object.keys(scheduledRelays)) {
      const id = Number(keyIdStr);
      if (validIds.has(id)) prunedRelays[id] = scheduledRelays[id];
    }
    scheduledRelays = prunedRelays;
    scheduledRelaysError = prunedErrors;

    if (targetKeys.length === 0) {
      scheduledRelaysLoading = {};
      return;
    }

    const loadingMap: Record<number, boolean> = {};
    for (const k of targetKeys) {
      loadingMap[k.id] = true;
    }
    scheduledRelaysLoading = loadingMap;

    const results = await Promise.all(
      targetKeys.map(async (k) => {
        try {
          const res = await api.listRelays(k.id);
          return {
            keyId: k.id,
            ok: true as const,
            relays: Array.isArray(res.relays) ? res.relays : []
          };
        } catch {
          return { keyId: k.id, ok: false as const, relays: [] as Relay[] };
        }
      })
    );
    if (destroyed || seq !== scheduledRelaysSeq) return;

    const nextRelays: Record<number, Relay[]> = { ...scheduledRelays };
    const nextErrors: Record<number, boolean> = {};
    for (const item of results) {
      if (item.ok) {
        nextRelays[item.keyId] = item.relays;
      } else {
        // Never keep showing the previous (possibly wrong) relay chips for a
        // key whose refresh failed: drop them so the card falls back to the
        // count + error notice instead of stale data.
        delete nextRelays[item.keyId];
        nextErrors[item.keyId] = true;
      }
    }
    scheduledRelays = nextRelays;
    scheduledRelaysError = nextErrors;
    scheduledRelaysLoading = {};
  }

  async function loadStreamKeys() {
    if (destroyed) return;
    const seq = ++streamKeysSeq;
    streamKeysLoading = true;
    streamKeysError = null;
    try {
      const res = await api.listStreamKeys();
      if (destroyed || seq !== streamKeysSeq) return;
      const list = Array.isArray(res.stream_keys) ? res.stream_keys : [];
      streamKeys = list;
      const liveIds = new Set(streamsStore.items.map((s) => s.stream_key_id));
      const targets = list.filter((k) => {
        if (liveIds.has(k.id) || k.is_live) return false;
        return hasScheduledPlan(getPlanSummary(k));
      });
      await loadScheduledRelays(targets);
      if (destroyed || seq !== streamKeysSeq) return;
      if (focusAfterWizardRefresh) {
        focusAfterWizardRefresh = false;
        await tick();
        const active = document.activeElement;
        if (active === null || active === document.body) {
          focusAfterCancel('scheduled');
        }
      }
    } catch (err) {
      if (destroyed || seq !== streamKeysSeq) return;
      if (err instanceof ApiError && err.status === 401) return;
      streamKeysError =
        err instanceof Error && err.message ? err.message : t('plan.scheduledLoadError');
    } finally {
      if (!destroyed && seq === streamKeysSeq) {
        streamKeysLoading = false;
      }
    }
  }

  function handleRefreshAll() {
    if (destroyed) return;
    void streamsStore.fetch();
    void loadStreamKeys();
  }

  // The cancel buttons remove themselves (and sometimes their whole card) when
  // the setup is gone, so move focus to a stable element inside the region the
  // action happened in instead of letting it fall back to <body>.
  function focusAfterCancel(kind: 'scheduled' | 'live', streamId?: number) {
    if (kind === 'live' && streamId !== undefined) {
      const card = document.querySelector<HTMLElement>(`[data-stream-card="${streamId}"]`);
      if (card) {
        card.focus();
        return;
      }
    }
    if (kind === 'scheduled') {
      const section = document.querySelector<HTMLElement>('[data-scheduled-plan-section]');
      if (section) {
        section.focus();
        return;
      }
    }
    const target =
      document.querySelector<HTMLElement>('[data-streams-wizard]') ??
      document.querySelector<HTMLElement>('[data-streams-refresh]');
    target?.focus();
  }

  async function handleCancelLivePlan(stream: Stream) {
    if (relaysStore.isCancellingPlan(stream.stream_key_id)) return;
    const trigger = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    try {
      const res = await relaysStore.cancelBroadcastPlan(stream.stream_key_id);
      notifyCancelPlanResult(
        res.overrides_cleared,
        res.defaults_restored,
        stream.title || maskSecret(stream.stream_key)
      );
      streamKeys = streamKeys.map((k) =>
        k.id === stream.stream_key_id
          ? { ...k, broadcast_plan: res.broadcast_plan ?? clearedPlanSummary() }
          : k
      );
      await tick();
      if (document.activeElement === trigger || document.activeElement === document.body) {
        focusAfterCancel('live', stream.id);
      }
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t('plan.cancelFailed'));
    }
  }

  async function handleCancelScheduledPlan(key: StreamKey) {
    if (relaysStore.isCancellingPlan(key.id)) return;
    const trigger = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    try {
      const res = await relaysStore.cancelBroadcastPlan(key.id);
      notifyCancelPlanResult(
        res.overrides_cleared,
        res.defaults_restored,
        key.title || maskSecret(key.stream_key)
      );
      streamKeys = streamKeys.map((k) =>
        k.id === key.id ? { ...k, broadcast_plan: res.broadcast_plan ?? clearedPlanSummary() } : k
      );
      const nextRelays = { ...scheduledRelays };
      delete nextRelays[key.id];
      scheduledRelays = nextRelays;

      await tick();
      if (document.activeElement === trigger || document.activeElement === document.body) {
        focusAfterCancel('scheduled');
      }
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t('plan.cancelFailed'));
    }
  }

  onMount(() => {
    streamsStore.fetch();
    void loadStreamKeys();
    const timer = setInterval(() => {
      nowMs = statsStore.serverNowMs;
    }, 1000);
    return () => {
      destroyed = true;
      clearInterval(timer);
    };
  });

  // Reload stream keys when a live stream ends so keys leaving live status update
  // their is_live flag and scheduled plan summary promptly.
  let prevLiveStreamIds = new Set<number>();
  $effect(() => {
    const currentIds = new Set(streamsStore.items.map((s) => s.id));
    let ended = false;
    for (const id of prevLiveStreamIds) {
      if (!currentIds.has(id)) {
        ended = true;
        break;
      }
    }
    prevLiveStreamIds = currentIds;
    if (ended) {
      untrack(() => {
        void loadStreamKeys();
      });
    }
  });

  // Apply or cancel broadcast setups from anywhere in the app (the wizard's
  // global toast may outlive this page's mount, and the action can also come
  // from another open page): reload summaries and live relay views.
  let seenPlanVersion = relaysStore.planVersion;
  $effect(() => {
    const version = relaysStore.planVersion;
    if (version === seenPlanVersion) return;
    seenPlanVersion = version;
    if (destroyed) return;
    untrack(() => {
      void streamsStore.fetch();
      void loadStreamKeys();
    });
  });

  $effect(() => {
    nowMs = statsStore.serverNowMs;
  });

  // Close the preview modal when the stream it shows leaves the active list
  // (publisher stopped, kicked, or the key was disabled).
  $effect(() => {
    const id = previewStream?.id;
    if (id === undefined || !streamsStore.loaded) return;
    if (!streamsStore.items.some((s) => s.id === id)) {
      previewStream = null;
    }
  });

  function toggleCollapse(id: number) {
    collapsedIds = { ...collapsedIds, [id]: !collapsedIds[id] };
  }

  async function confirmKick() {
    if (!kickTarget) return;
    const target = kickTarget;
    kicking = true;
    try {
      await streamsStore.kick(target.id);
      if (previewStream?.id === target.id) {
        previewStream = null;
      }
      toast.success(t('streams.toastKicked', { name: target.title || maskSecret(target.stream_key) }));
      kickTarget = null;
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('streams.toastKickFailed'));
    } finally {
      kicking = false;
    }
  }

  function boundKeyIds(relay: Relay): number[] {
    return Array.isArray(relay.bound_stream_key_ids) ? relay.bound_stream_key_ids : [];
  }

  function canManageRelay(relay: Relay): boolean {
    return authStore.isAdmin || relay.user_id === (authStore.user?.id ?? -1);
  }

  function streamKeyLabel(keyId: number): string {
    const live = streamsStore.items.find((s) => s.stream_key_id === keyId);
    if (live) return live.title || maskSecret(live.stream_key);
    return t('common.keyFallbackLabel', { id: keyId });
  }

  function boundKeysTitle(ids: number[]): string {
    return ids.map((id) => streamKeyLabel(id)).join(t('common.listSeparator'));
  }

  function relayEffectiveOn(relay: Relay): boolean {
    if (!relay.is_enabled) return false;
    const binding = typeof relay.binding_enabled === 'boolean' ? relay.binding_enabled : true;
    return typeof relay.live_override === 'boolean' ? relay.live_override : binding;
  }

  // Live bound keys whose effective switch (temporary override, else persistent
  // per-key switch) is on. Keys with the target switched off have no relay
  // worker or standby entry, so force reconnect neither affects nor counts them.
  function effectiveLiveBoundKeyIds(relay: Relay): number[] {
    const bound = new Set(boundKeyIds(relay));
    const ids: number[] = [];
    for (const s of streamsStore.items) {
      if (!bound.has(s.stream_key_id)) continue;
      const row = s.relays.find((r) => r.id === relay.id);
      if (row && relayEffectiveOn(row)) ids.push(s.stream_key_id);
    }
    return ids;
  }

  function otherLiveBoundKeyIds(stream: Stream, relay: Relay): number[] {
    return effectiveLiveBoundKeyIds(relay).filter((id) => id !== stream.stream_key_id);
  }

  async function handleLiveOverride(stream: Stream, relay: Relay, next: boolean | null) {
    if (!canManageRelay(relay)) return;
    if (next !== null && !relay.is_enabled) return;
    if (relaysStore.isSettingLiveOverride(stream.stream_key_id, relay.id)) return;
    try {
      await relaysStore.setLiveOverride(stream.stream_key_id, relay.id, next);
      if (next === true) {
        toast.success(t('streams.toastLiveOverrideOn', { name: relay.name }));
      } else if (next === false) {
        toast.success(t('streams.toastLiveOverrideOff', { name: relay.name }));
      } else {
        toast.success(t('streams.toastLiveOverrideReset', { name: relay.name }));
      }
      if (boundKeyIds(relay).length > 1) {
        void streamsStore.fetch();
      }
    } catch (err) {
      toast.error(
        err instanceof Error && err.message ? err.message : t('streams.toastLiveOverrideFailed')
      );
    }
  }

  function selectBroadcastMode(stream: Stream, relay: Relay, mode: 'default' | 'on' | 'off') {
    if (!canManageRelay(relay) || !relay.is_enabled) return;
    if (relaysStore.isSettingLiveOverride(stream.stream_key_id, relay.id)) return;
    const bindingOn = typeof relay.binding_enabled === 'boolean' ? relay.binding_enabled : true;
    const hasOverride = typeof relay.live_override === 'boolean';

    if (mode === 'default') {
      if (!hasOverride) return;
      void handleLiveOverride(stream, relay, null);
      return;
    }
    if (mode === 'on') {
      if (hasOverride && relay.live_override === true) return;
      if (!bindingOn) {
        void handleLiveOverride(stream, relay, true);
      } else if (hasOverride) {
        void handleLiveOverride(stream, relay, null);
      }
      return;
    }
    if (hasOverride && relay.live_override === false) return;
    if (bindingOn) {
      void handleLiveOverride(stream, relay, false);
    } else if (hasOverride) {
      void handleLiveOverride(stream, relay, null);
    }
  }

  function requestRestartRelay(stream: Stream, relay: Relay) {
    if (!canManageRelay(relay)) return;
    const otherLiveIds = otherLiveBoundKeyIds(stream, relay);
    if (otherLiveIds.length > 0) {
      sharedRelayConfirm = { stream, relay, otherLiveIds };
      return;
    }
    executeRestartRelay(stream, relay);
  }

  async function executeRestartRelay(stream: Stream, relay: Relay) {
    const affectsOtherLive = otherLiveBoundKeyIds(stream, relay).length > 0;
    const affectedLiveCount = effectiveLiveBoundKeyIds(relay).length;
    try {
      const res = await relaysStore.restart(relay.id);
      if (res.restarted) {
        toast.success(
          affectsOtherLive
            ? tPlural(
                affectedLiveCount,
                'streams.toastRestartedShared_one',
                'streams.toastRestartedShared_other',
                { name: relay.name }
              )
            : t('streams.toastRestarted', { name: relay.name })
        );
      } else {
        toast.warning(t('streams.toastRestartSkipped', { name: relay.name }));
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('streams.toastRestartFailed'));
    } finally {
      if (sharedRelayConfirm?.relay.id === relay.id) {
        sharedRelayConfirm = null;
      }
    }
  }

  async function handleSwitchCandidate(stream: Stream, relay: Relay) {
    if (!canManageRelay(relay) || relaysStore.isSettingCandidate(relay.id)) return;
    try {
      await relaysStore.setCandidate(relay.id, stream.stream_key_id);
      const keyLabel = stream.title || maskSecret(stream.stream_key);
      toast.success(t('streams.switchCandidateSuccess', { key: keyLabel }));
      void streamsStore.fetch();
    } catch (err) {
      toast.error(
        err instanceof Error && err.message ? err.message : t('streams.switchCandidateFailed')
      );
    }
  }

  function maskRelayUrl(url: string): string {
    return url.trim();
  }
</script>

<div class="space-y-6">
  <!-- Header -->
  <div class="flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between">
    <div>
      <h1 class="text-2xl font-semibold tracking-tight text-zinc-50">{t('streams.title')}</h1>
      <p class="mt-1 text-sm text-zinc-400">
        {t('streams.subtitle')}
      </p>
    </div>

    <div class="flex flex-wrap items-center justify-end gap-2 max-sm:w-full">
      <button
        type="button"
        data-streams-refresh
        onclick={handleRefreshAll}
        disabled={streamsStore.loading || streamKeysLoading}
        class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900/80 px-3.5 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50 max-sm:flex-1"
      >
        <Icon name={streamsStore.loading || streamKeysLoading ? 'spinner' : 'refresh'} size={14} />
        <span>{t('common.refresh')}</span>
      </button>
      <button
        type="button"
        data-streams-wizard
        onclick={() => {
          wizardKeyId = null;
          wizardOpen = true;
        }}
        class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1.5 rounded-xl bg-emerald-500 px-4 text-xs font-semibold whitespace-nowrap text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 max-sm:flex-1"
      >
        <Icon name="clipboard-list" size={15} />
        <span>{t('wizard.openButton')}</span>
      </button>
    </div>
  </div>

  <!-- Error -->
  {#if streamsStore.error}
    <div
      role="alert"
      class="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-rose-500/30 bg-rose-500/10 px-5 py-4 text-sm text-rose-200"
    >
      <div class="flex items-center gap-2.5">
        <Icon name="alert" size={18} class="text-rose-400" />
        <span>{streamsStore.error}</span>
      </div>
      <button
        type="button"
        onclick={() => streamsStore.fetch()}
        class="inline-flex min-h-[36px] cursor-pointer items-center gap-1.5 rounded-xl border border-rose-400/30 bg-rose-500/15 px-3 text-xs font-medium text-rose-100 hover:bg-rose-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400"
      >
        <Icon name="refresh" size={14} />
        <span>{t('common.retry')}</span>
      </button>
    </div>
  {/if}

  <!-- Scheduled Next-Broadcast Setups -->
  {#if streamKeysError}
    <div
      role="alert"
      class="flex flex-wrap items-center justify-between gap-2.5 rounded-xl border border-amber-500/30 bg-amber-500/8 px-4 py-2.5 text-xs text-amber-200"
    >
      <div class="flex min-w-0 items-center gap-2">
        <Icon name="alert" size={14} class="shrink-0 text-amber-400" />
        <span class="break-words">{streamKeysError}</span>
      </div>
      <button
        type="button"
        onclick={() => void loadStreamKeys()}
        class="inline-flex min-h-[32px] shrink-0 cursor-pointer items-center gap-1 rounded-lg border border-amber-400/30 bg-amber-500/15 px-2.5 text-xs font-medium text-amber-100 hover:bg-amber-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-amber-400/70"
      >
        <Icon name="refresh" size={12} />
        <span>{t('common.retry')}</span>
      </button>
    </div>
  {:else if scheduledKeys.length > 0}
    <section
      aria-label={t('plan.scheduledHeading')}
      data-scheduled-plan-section
      tabindex="-1"
      class="space-y-3 focus:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-amber-400/60"
    >
      <div class="space-y-0.5">
        <h2 class="flex flex-wrap items-center gap-2 text-sm font-semibold text-amber-200">
          <span>{t('plan.scheduledHeading')}</span>
          <span class="font-mono-num rounded-full border border-amber-500/30 bg-amber-500/12 px-2 py-0.5 text-[11px] font-medium text-amber-300">
            {scheduledKeys.length}
          </span>
        </h2>
        <p class="text-xs leading-relaxed text-zinc-400">{t('plan.scheduledDesc')}</p>
      </div>

      <div class="space-y-3">
        {#each scheduledKeys as key (key.id)}
          {const keyLabel = $derived(formatKeyLabel(key))}
          {const plan = $derived(getPlanSummary(key))}
          {const keyRelays = $derived(scheduledRelays[key.id] ?? [])}
          {const pendingRelays = $derived(
            keyRelays.filter((r) => typeof r.pending_override === 'boolean')
          )}
          {const revertible = $derived(revertibleRelays(keyRelays))}
          {const keyRelaysLoading = $derived(Boolean(scheduledRelaysLoading[key.id]))}
          {const keyRelaysFailed = $derived(Boolean(scheduledRelaysError[key.id]))}
          {const cancelling = $derived(relaysStore.isCancellingPlan(key.id))}
          <Card padding="p-4 sm:p-5" class="border-amber-500/25 bg-amber-500/4">
            <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
              <div class="min-w-0 flex-1 space-y-2">
                <div class="space-y-1">
                  <div class="flex flex-wrap items-center gap-2">
                    <span class="truncate text-sm font-semibold text-zinc-100">{keyLabel}</span>
                    {#if !key.is_enabled}
                      <span class="inline-flex shrink-0 items-center rounded-full border border-white/10 bg-zinc-800/80 px-2 py-0.5 text-[10px] font-medium whitespace-nowrap text-zinc-400">
                        {t('common.disabled')}
                      </span>
                    {/if}
                    <span class="font-mono-num rounded-md border border-white/10 bg-zinc-950/70 px-2 py-0.5 text-[11px] text-zinc-300">
                      {key.app_name}
                    </span>
                    {#if authStore.isAdmin}
                      <span class="rounded-md border border-white/10 bg-zinc-800/80 px-2 py-0.5 text-[11px] text-zinc-300">
                        {key.username}
                      </span>
                    {/if}
                  </div>
                  {#if !key.is_enabled}
                    <p class="text-[11px] leading-relaxed text-zinc-400">
                      {t('plan.scheduledDisabledNote')}
                    </p>
                  {/if}
                </div>

                <div class="flex flex-wrap items-center gap-1.5">
                  {#if pendingRelays.length > 0}
                    {#each pendingRelays as relay (relay.id)}
                      <span
                        class="inline-flex max-w-full items-center gap-1.5 rounded-lg border border-amber-500/35 bg-amber-500/10 px-2 py-1 text-xs text-amber-100"
                      >
                        <PlatformIcon platform={relay.platform} size={13} colored />
                        <span class="truncate">{relay.name}</span>
                        <span class="h-1.5 w-1.5 shrink-0 rounded-full bg-amber-400" aria-hidden="true"></span>
                        <span class="shrink-0 text-[10px] font-medium whitespace-nowrap text-amber-300">
                          {relay.pending_override === true
                            ? t('streams.pendingOverrideOnBadge')
                            : t('streams.pendingOverrideOffBadge')}
                        </span>
                      </span>
                    {/each}
                  {:else if keyRelaysLoading && plan.pending_overrides > 0}
                    <span class="inline-flex items-center gap-1.5 text-xs text-zinc-400">
                      <Icon name="spinner" size={12} />
                      <span>{t('plan.scheduledRelaysLoading')}</span>
                    </span>
                  {:else if plan.pending_overrides > 0}
                    <span class="inline-flex items-center gap-1.5 rounded-lg border border-amber-500/30 bg-amber-500/10 px-2 py-1 text-xs text-amber-200">
                      <span>
                        {tPlural(
                          plan.pending_overrides,
                          'plan.summaryOverrides_one',
                          'plan.summaryOverrides_other'
                        )}
                      </span>
                      {#if keyRelaysFailed}
                        <span class="text-amber-300/75">· {t('plan.scheduledRelaysError')}</span>
                      {/if}
                    </span>
                  {/if}

                  {#if revertible.length > 0}
                    {#each revertible as relay (relay.id)}
                      <span
                        class="inline-flex max-w-full items-center gap-1.5 rounded-lg border border-amber-500/25 bg-amber-500/6 px-2 py-1 text-xs text-amber-200/90"
                      >
                        <Icon name="refresh" size={12} class="shrink-0 text-amber-300/80" />
                        <PlatformIcon platform={relay.platform} size={13} colored />
                        <span class="truncate">{relay.name}</span>
                        <span class="text-amber-300/60" aria-hidden="true">·</span>
                        <span class="shrink-0 text-[10px] font-medium whitespace-nowrap text-amber-200">
                          {t('plan.restoreDefaultBadge', {
                            state: relay.restore_default_to
                              ? t('wizard.stateOn')
                              : t('wizard.stateOff')
                          })}
                        </span>
                      </span>
                    {/each}
                  {:else if plan.revertible_defaults > 0}
                    <span
                      class="inline-flex items-center gap-1.5 rounded-lg border border-amber-500/25 bg-amber-500/6 px-2 py-1 text-xs text-amber-200/90"
                    >
                      <Icon name="refresh" size={12} class="shrink-0 text-amber-300/80" />
                      <span>
                        {pendingRelays.length > 0 || plan.pending_overrides > 0
                          ? tPlural(
                              plan.revertible_defaults,
                              'plan.revertibleNote_one',
                              'plan.revertibleNote_other'
                            )
                          : tPlural(
                              plan.revertible_defaults,
                              'plan.summaryDefaults_one',
                              'plan.summaryDefaults_other'
                            )}
                      </span>
                    </span>
                  {/if}
                </div>
              </div>

              <div class="flex shrink-0 flex-wrap items-center gap-2 max-sm:w-full">
                {#if key.is_enabled}
                  <button
                    type="button"
                    disabled={cancelling}
                    aria-label={t('plan.editForKeyAria', { key: keyLabel })}
                    onclick={() => {
                      wizardKeyId = key.id;
                      focusAfterWizardRefresh = true;
                      wizardOpen = true;
                    }}
                    class="inline-flex min-h-[40px] shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/12 bg-zinc-900 px-3.5 text-xs font-medium whitespace-nowrap text-zinc-100 transition-colors hover:border-white/22 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-55 max-sm:flex-1"
                  >
                    <Icon name="edit" size={14} />
                    <span>{t('plan.editButton')}</span>
                  </button>
                {/if}
                <CancelPlanButton
                  busy={cancelling}
                  disabled={cancelling}
                  ariaLabel={t('plan.cancelForKeyAria', { key: keyLabel })}
                  onclick={() => handleCancelScheduledPlan(key)}
                />
              </div>
            </div>
          </Card>
        {/each}
      </div>
    </section>
  {/if}

  <!-- Content -->
  {#if streamsStore.loading && !streamsStore.loaded}
    <div class="space-y-4">
      {#each [1, 2] as n (n)}
        <Card padding="p-6">
          <div class="space-y-4">
            <div class="h-6 w-52 animate-pulse rounded bg-zinc-800"></div>
            <div class="grid grid-cols-2 gap-3 sm:grid-cols-4">
              {#each [1, 2, 3, 4] as k (k)}
                <div class="h-14 animate-pulse rounded-xl bg-zinc-900"></div>
              {/each}
            </div>
          </div>
        </Card>
      {/each}
    </div>
  {:else if streamsStore.items.length === 0}
    <Card padding="p-10 sm:p-14">
      <div class="flex flex-col items-center justify-center text-center">
        <div
          class="mb-4 flex h-14 w-14 items-center justify-center rounded-2xl border border-white/10 bg-zinc-900 text-zinc-400"
        >
          <Icon name="streams" size={26} />
        </div>
        <h2 class="text-base font-semibold text-zinc-100">{t('streams.emptyTitle')}</h2>
        <p class="mt-2 max-w-md text-sm leading-relaxed text-zinc-400">
          {t('streams.emptyDesc')}
        </p>
        <button
          type="button"
          onclick={() => router.navigate('/stream-keys')}
          class="mt-6 inline-flex min-h-[42px] cursor-pointer items-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400"
        >
          <Icon name="keys" size={16} />
          <span>{t('streams.goToTargets')}</span>
        </button>
      </div>
    </Card>
  {:else}
    <div class="space-y-5">
      {#each streamsStore.items as stream (stream.id)}
        {const uptime = $derived(computeUptimeSeconds(stream.started_at, nowMs, stream.uptime_seconds))}
        {const isStreamReconnecting = $derived(stream.state === 'reconnecting')}
        {const graceRemaining = $derived(
          isStreamReconnecting ? computeGraceRemainingSeconds(stream.grace_until, nowMs) : null
        )}
        {const isExpanded = $derived(!collapsedIds[stream.id])}
        {const connectedCount = $derived(stream.relays.filter((r) => r.state === 'connected').length)}
        {const recording = $derived(stream.recording)}
        {const liveKeyPlan = $derived(
          streamKeys.find((k) => k.id === stream.stream_key_id)?.broadcast_plan
        )}
        {const liveOverrideCount = $derived(
          stream.relays.filter((r) => typeof r.live_override === 'boolean').length
        )}
        {const hasLiveOverrides = $derived(liveOverrideCount > 0)}
        {const liveDefaultsCount = $derived(liveKeyPlan?.revertible_defaults ?? 0)}
        {const hasLiveSetup = $derived(
          hasLiveOverrides || liveDefaultsCount > 0
        )}
        {const cancellingPlan = $derived(relaysStore.isCancellingPlan(stream.stream_key_id))}
        {const streamLabel = $derived(stream.title || maskSecret(stream.stream_key))}

        <Card padding="p-0" class={`overflow-hidden ${isStreamReconnecting ? 'console-card-reconnecting' : ''}`}>
          <!-- Stream Header -->
          <div
            tabindex="-1"
            data-stream-card={stream.id}
            class={`border-b p-5 focus:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-amber-400/60 sm:p-6 ${isStreamReconnecting ? 'border-amber-500/20 bg-amber-500/4' : 'border-white/8'}`}
          >
            <div class="flex flex-col gap-4 lg:flex-row lg:items-start lg:justify-between">
              <div class="min-w-0 space-y-2">
                <div class="flex flex-wrap items-center gap-2.5">
                  {#if isStreamReconnecting}
                    <span class="inline-flex shrink-0 items-center gap-1.5 rounded-full border border-amber-500/35 bg-amber-500/12 px-2.5 py-0.5 text-xs font-semibold whitespace-nowrap text-amber-300">
                      <span class="relative inline-flex h-2 w-2 items-center justify-center" aria-hidden="true">
                        <span class="animate-live-ping absolute inline-flex h-full w-full rounded-full bg-amber-400"></span>
                        <span class="relative inline-flex h-1.5 w-1.5 rounded-full bg-amber-400"></span>
                      </span>
                      {t('streams.stateReconnecting')}
                    </span>
                  {:else}
                    <span class="inline-flex items-center gap-1.5 rounded-full border border-emerald-500/35 bg-emerald-500/12 px-2.5 py-0.5 text-xs font-semibold text-emerald-300">
                      <span class="relative inline-flex h-2 w-2 items-center justify-center" aria-hidden="true">
                        <span class="animate-live-ping absolute inline-flex h-full w-full rounded-full bg-emerald-400"></span>
                        <span class="relative inline-flex h-1.5 w-1.5 rounded-full bg-emerald-400"></span>
                      </span>
                      LIVE
                    </span>
                  {/if}

                  {#if recording}
                    {#if recording.state === 'recording'}
                      <span
                        title={recording.filename || undefined}
                        class="font-mono-num inline-flex shrink-0 items-center gap-1.5 rounded-full border border-rose-500/35 bg-rose-500/12 px-2.5 py-0.5 text-xs font-semibold whitespace-nowrap text-rose-300"
                      >
                        <span class="relative inline-flex h-2 w-2 items-center justify-center" aria-hidden="true">
                          <span class="animate-live-ping absolute inline-flex h-full w-full rounded-full bg-rose-400"></span>
                          <span class="relative inline-flex h-1.5 w-1.5 rounded-full bg-rose-400"></span>
                        </span>
                        <span class="font-sans">{t('streams.recordingBadge')}</span>
                        <span class="text-rose-200/90">{formatBytes(recording.bytes)}</span>
                      </span>
                    {:else if recording.state === 'limit_reached'}
                      <span
                        title={recording.filename
                          ? `${t('streams.recordingLimitTooltip')} · ${recording.filename}`
                          : t('streams.recordingLimitTooltip')}
                        class="inline-flex shrink-0 items-center gap-1.5 rounded-full border border-amber-500/35 bg-amber-500/12 px-2.5 py-0.5 text-xs font-semibold whitespace-nowrap text-amber-300"
                      >
                        <span class="inline-flex h-1.5 w-1.5 rounded-full bg-amber-400" aria-hidden="true"></span>
                        <span>{t('streams.recordingLimitBadge')}</span>
                      </span>
                    {:else if recording.state === 'error'}
                      <span
                        title={recording.filename
                          ? `${t('streams.recordingErrorTooltip')} · ${recording.filename}`
                          : t('streams.recordingErrorTooltip')}
                        class="inline-flex shrink-0 items-center gap-1.5 rounded-full border border-rose-500/35 bg-rose-500/12 px-2.5 py-0.5 text-xs font-semibold whitespace-nowrap text-rose-300"
                      >
                        <span class="inline-flex h-1.5 w-1.5 rounded-full bg-rose-400" aria-hidden="true"></span>
                        <span>{t('streams.recordingErrorBadge')}</span>
                      </span>
                    {/if}
                  {/if}

                  <h2 class="truncate text-lg font-semibold tracking-tight text-zinc-50">
                    {stream.title || maskSecret(stream.stream_key)}
                  </h2>

                  {#if authStore.isAdmin}
                    <span class="rounded-md border border-white/10 bg-zinc-800/80 px-2 py-0.5 text-xs text-zinc-300">
                      {stream.username}
                    </span>
                  {/if}
                </div>

                <!-- App / Key + Codecs -->
                <div class="flex flex-wrap items-center gap-x-3 gap-y-2 text-xs text-zinc-400">
                  <div class="inline-flex max-w-full items-center gap-1 rounded-lg border border-white/10 bg-zinc-950/70 px-2.5 py-1">
                    <span class="font-mono-num truncate text-zinc-200">
                      {stream.app}/{maskSecret(stream.stream_key)}
                    </span>
                  </div>

                  <div class="flex flex-wrap items-center gap-1.5">
                    {#if stream.video_codec}
                      <span class="font-mono-num rounded-md border border-sky-500/25 bg-sky-500/10 px-2 py-0.5 text-[11px] text-sky-200">
                        {stream.video_codec}
                      </span>
                    {/if}
                    {#if stream.audio_codec}
                      <span class="font-mono-num rounded-md border border-white/10 bg-zinc-800/90 px-2 py-0.5 text-[11px] text-zinc-200">
                        {stream.audio_codec}
                      </span>
                    {/if}
                    {#if stream.width > 0 && stream.height > 0}
                      <span class="font-mono-num rounded-md border border-white/10 bg-zinc-800/90 px-2 py-0.5 text-[11px] text-zinc-200">
                        {stream.width}×{stream.height}
                      </span>
                    {/if}
                  </div>
                </div>
              </div>

              <!-- Actions -->
              <div class="flex w-full flex-wrap items-center gap-2 lg:w-auto lg:shrink-0 lg:justify-end">
                <button
                  type="button"
                  onclick={() => (previewStream = stream)}
                  class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1.5 rounded-xl bg-emerald-500 px-3.5 text-xs font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 max-sm:flex-1"
                >
                  <Icon name="play" size={14} />
                  <span>{t('streams.preview')}</span>
                </button>
                <button
                  type="button"
                  onclick={() => (kickTarget = stream)}
                  class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-rose-500/30 bg-rose-500/10 px-3.5 text-xs font-medium text-rose-200 transition-colors hover:border-rose-400/50 hover:bg-rose-500/20 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400 max-sm:flex-1"
                >
                  <Icon name="stop" size={14} />
                  <span>{t('streams.kick')}</span>
                </button>
                {#if hasLiveSetup}
                  <CancelPlanButton
                    busy={cancellingPlan}
                    disabled={cancellingPlan}
                    ariaLabel={t('plan.cancelForKeyAria', { key: streamLabel })}
                    describedBy={`live-plan-hint-${stream.id}`}
                    mobile="grow"
                    onclick={() => handleCancelLivePlan(stream)}
                  />
                {/if}
                <button
                  type="button"
                  onclick={() => toggleCollapse(stream.id)}
                  aria-expanded={isExpanded}
                  class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1 rounded-xl border border-white/10 bg-zinc-900/80 px-3 text-xs font-medium whitespace-nowrap text-zinc-300 transition-colors hover:border-white/20 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:flex-1"
                >
                  <span>{t('streams.relaysCount', { connected: connectedCount, total: stream.relays.length })}</span>
                  <Icon
                    name="chevron-right"
                    size={14}
                    class={`transition-transform duration-150 ${isExpanded ? 'rotate-90' : ''}`}
                  />
                </button>
              </div>
            </div>

            {#if hasLiveSetup}
              <p
                id={`live-plan-hint-${stream.id}`}
                class="mt-3 flex items-start gap-1.5 text-[11px] leading-relaxed text-amber-200/90"
              >
                <Icon name="info" size={12} class="mt-0.5 shrink-0 text-amber-400" />
                <span>
                  {t('plan.liveCancelHint', {
                    summary: formatSetupSummaryCounts(liveOverrideCount, liveDefaultsCount)
                  })}
                </span>
              </p>
            {/if}

            {#if isStreamReconnecting}
              <div class="mt-4 flex items-start gap-2 rounded-xl border border-amber-500/30 bg-amber-500/10 px-3.5 py-2.5 text-xs text-amber-200">
                <Icon name="alert" size={14} class="mt-0.5 shrink-0 text-amber-400" />
                <span class="tabular-nums min-w-0 leading-relaxed">
                  {graceRemaining !== null
                    ? t('streams.reconnectingHintCountdown', { seconds: graceRemaining })
                    : t('streams.reconnectingHint')}
                </span>
              </div>
            {/if}

            {#if recording?.state === 'limit_reached'}
              <div class={`${isStreamReconnecting ? 'mt-2.5' : 'mt-4'} flex items-start gap-2 rounded-xl border border-amber-500/30 bg-amber-500/10 px-3.5 py-2.5 text-xs text-amber-200`}>
                <Icon name="alert" size={14} class="mt-0.5 shrink-0 text-amber-400" />
                <div class="min-w-0 flex-1 space-y-1 leading-relaxed">
                  <p>{t('streams.recordingLimitHint', { size: formatBytes(recording.bytes) })}</p>
                  {#if recording.filename}
                    <p class="font-mono-num break-all text-[11px] text-amber-200/85">
                      {recording.filename}
                    </p>
                  {/if}
                </div>
              </div>
            {:else if recording?.state === 'error'}
              <div class={`${isStreamReconnecting ? 'mt-2.5' : 'mt-4'} flex items-start gap-2 rounded-xl border border-rose-500/30 bg-rose-500/10 px-3.5 py-2.5 text-xs text-rose-200`}>
                <Icon name="alert" size={14} class="mt-0.5 shrink-0 text-rose-400" />
                <div class="min-w-0 flex-1 space-y-1 leading-relaxed">
                  <p>{t('streams.recordingErrorHint')}</p>
                  {#if recording.filename}
                    <p class="font-mono-num break-all text-[11px] text-rose-200/85">
                      {recording.filename}
                    </p>
                  {/if}
                </div>
              </div>
            {/if}

            <!-- Metrics Strip -->
            <div class="mt-5 grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-6">
              <div class="rounded-xl border border-white/6 bg-zinc-950/50 px-3 py-2.5">
                <div class="text-[11px] text-zinc-400">{t('streams.metricBitrate')}</div>
                <div class="font-mono-num mt-0.5 text-sm font-semibold text-sky-300">
                  {formatBitrate(stream.bitrate_kbps)}
                </div>
              </div>
              <div class="rounded-xl border border-white/6 bg-zinc-950/50 px-3 py-2.5">
                <div class="text-[11px] text-zinc-400">{t('streams.metricFps')}</div>
                <div class="font-mono-num mt-0.5 text-sm font-semibold text-zinc-100">
                  {stream.fps > 0 ? stream.fps.toFixed(1) : '—'}
                </div>
              </div>
              <div class="rounded-xl border border-white/6 bg-zinc-950/50 px-3 py-2.5">
                <div class="text-[11px] text-zinc-400">{t('streams.metricViewers')}</div>
                <div class="font-mono-num mt-0.5 text-sm font-semibold text-zinc-100">
                  {stream.viewers}
                </div>
              </div>
              <div class="rounded-xl border border-white/6 bg-zinc-950/50 px-3 py-2.5">
                <div class="text-[11px] text-zinc-400">{t('streams.metricDuration')}</div>
                <div class="font-mono-num mt-0.5 text-sm font-semibold text-zinc-100">
                  {formatUptime(uptime)}
                </div>
              </div>
              <div class="rounded-xl border border-white/6 bg-zinc-950/50 px-3 py-2.5">
                <div class="text-[11px] text-zinc-400">{t('streams.metricBytesIn')}</div>
                <div class="font-mono-num mt-0.5 text-sm font-semibold text-zinc-200">
                  {formatBytes(stream.bytes_in)}
                </div>
              </div>
              <div class="rounded-xl border border-white/6 bg-zinc-950/50 px-3 py-2.5">
                <div class="text-[11px] text-zinc-400">{t('streams.metricSourceIp')}</div>
                <div
                  class="font-mono-num mt-0.5 truncate text-xs leading-5 text-zinc-300"
                  title={stream.remote_addr}
                >
                  {stream.remote_addr || '—'}
                </div>
              </div>
            </div>
          </div>

          <!-- Relays Grid -->
          {#if isExpanded}
            <div class="bg-zinc-950/35 p-5 sm:p-6">
              {#if stream.relays.length === 0}
                <div
                  class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-dashed border-white/10 bg-zinc-950/50 px-4 py-4 text-xs text-zinc-400"
                >
                  <span>{t('streams.noRelays')}</span>
                  <button
                    type="button"
                    onclick={() => router.navigate('/stream-keys')}
                    class="inline-flex min-h-[34px] cursor-pointer items-center gap-1.5 rounded-lg border border-white/12 bg-zinc-800 px-3 text-xs font-medium text-zinc-100 hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
                  >
                    <Icon name="plus" size={13} />
                    <span>{t('streams.goAddRelay')}</span>
                  </button>
                </div>
              {:else}
                <div class="grid grid-cols-1 gap-3.5 md:grid-cols-2 xl:grid-cols-3">
                  {#each stream.relays as relay (relay.id)}
                    {const overriding = $derived(
                      relaysStore.isSettingLiveOverride(stream.stream_key_id, relay.id)
                    )}
                    {const restarting = $derived(relaysStore.isRestarting(relay.id))}
                    {const settingCandidate = $derived(relaysStore.isSettingCandidate(relay.id))}
                    {const bindingOn = $derived(
                      typeof relay.binding_enabled === 'boolean' ? relay.binding_enabled : true
                    )}
                    {const hasOverride = $derived(typeof relay.live_override === 'boolean')}
                    {const effectiveOn = $derived(
                      hasOverride ? relay.live_override === true : bindingOn
                    )}
                    {const globallyDisabled = $derived(!relay.is_enabled)}
                    {const streamLabel = $derived(stream.title || maskSecret(stream.stream_key))}
                    {const activeMode = $derived(
                      !hasOverride
                        ? 'default'
                        : relay.live_override === true
                          ? 'on'
                          : 'off'
                    )}
                    {const followDefaultLabel = $derived(
                      bindingOn ? t('streams.followDefaultOn') : t('streams.followDefaultOff')
                    )}
                    {const relayBoundIds = $derived(boundKeyIds(relay))}
                    {const isSharedRelay = $derived(
                      relayBoundIds.length > 1 ||
                        relayBoundIds.some((id) => id !== stream.stream_key_id)
                    )}
                    {const standbyOwnerKnown = $derived(
                      typeof relay.active_stream_key_id === 'number' &&
                        streamsStore.items.some((s) => s.stream_key_id === relay.active_stream_key_id)
                    )}
                    {const canManage = $derived(canManageRelay(relay))}
                    {const errorClass = $derived(relay.last_error_class ?? '')}
                    {const errorClassBadge = $derived(getRelayErrorClassBadge(relay))}
                    {const isStoppedError = $derived(relay.state === 'error')}
                    {const isReconnecting = $derived(relay.state === 'reconnecting')}
                    {const errorHint = $derived(relayErrorHint(relay.last_error))}
                    {const showPermanentHint = $derived(isStoppedError && errorClass === 'permanent')}
                    {const showOneTimeFallbackHint = $derived(
                      isStoppedError && relay.is_one_time && !showPermanentHint && !errorHint
                    )}
                    <div
                      class="flex min-w-0 flex-col justify-between gap-3.5 rounded-xl border border-white/8 bg-zinc-900/75 p-4 transition-colors hover:border-white/14"
                    >
                      <div class="space-y-2.5">
                        <div class="flex items-start justify-between gap-2">
                          <div class="min-w-0 flex-1">
                            <div class="flex flex-wrap items-center gap-1.5">
                              <PlatformBadge platform={relay.platform} />
                              <span class="truncate text-sm font-medium text-zinc-100">
                                {relay.name}
                              </span>
                              {#if isSharedRelay}
                                <span
                                  title={t('streams.sharedTooltip', { keys: boundKeysTitle(relayBoundIds) })}
                                  class="inline-flex shrink-0 items-center gap-1 rounded-md border border-violet-500/30 bg-violet-500/10 px-1.5 py-0.5 text-[10px] font-medium whitespace-nowrap text-violet-300"
                                >
                                  <Icon name="link" size={10} />
                                  <span>{tPlural(relayBoundIds.length, 'streams.sharedBadge_one', 'streams.sharedBadge_other')}</span>
                                  <span class="sr-only">{t('streams.sharedSrOnly', { keys: boundKeysTitle(relayBoundIds) })}</span>
                                </span>
                              {/if}
                              {#if relay.is_one_time}
                                <span
                                  class="inline-flex shrink-0 items-center rounded-md border border-sky-500/30 bg-sky-500/10 px-1.5 py-0.5 text-[10px] font-medium whitespace-nowrap text-sky-300"
                                >
                                  {t('streams.oneTimeBadge')}
                                </span>
                              {/if}
                              {#if globallyDisabled}
                                <span
                                  class="inline-flex shrink-0 items-center rounded-md border border-white/10 bg-zinc-800/90 px-1.5 py-0.5 text-[10px] font-medium whitespace-nowrap text-zinc-400"
                                >
                                  {t('streams.globallyDisabledLabel')}
                                </span>
                              {:else if hasOverride}
                                <span
                                  class="inline-flex shrink-0 items-center rounded-md border border-amber-500/35 bg-amber-500/12 px-1.5 py-0.5 text-[10px] font-medium whitespace-nowrap text-amber-300"
                                >
                                  {relay.live_override === true
                                    ? t('streams.liveOverrideOnBadge')
                                    : t('streams.liveOverrideOffBadge')}
                                </span>
                              {/if}
                            </div>
                            <p
                              class="font-mono-num mt-1.5 break-all text-[11px] text-zinc-400 sm:truncate"
                              title={maskRelayUrl(relay.rtmp_url)}
                            >
                              {maskRelayUrl(relay.rtmp_url)}
                            </p>
                          </div>
                          <div class="flex shrink-0 flex-col items-end gap-1">
                            <StatusBadge state={relay.state} />
                            {#if isReconnecting && errorClassBadge}
                              <span
                                class="inline-flex shrink-0 items-center rounded-full border border-amber-500/25 bg-amber-500/10 px-1.5 py-0 text-[10px] font-medium whitespace-nowrap text-amber-300/90"
                              >
                                {errorClassBadge.label}
                              </span>
                            {/if}
                          </div>
                        </div>

                        <div class="grid grid-cols-3 gap-2 rounded-lg border border-white/6 bg-zinc-950/60 px-2.5 py-2 text-[11px]">
                          <div>
                            <div class="text-zinc-400">{t('streams.relayOutBitrate')}</div>
                            <div class="font-mono-num mt-0.5 font-medium text-purple-300">
                              {formatBitrate(relay.bitrate_kbps)}
                            </div>
                          </div>
                          <div>
                            <div class="text-zinc-400">{t('streams.relayDropped')}</div>
                            <div
                              class={`font-mono-num mt-0.5 font-medium ${
                                relay.dropped_frames > 0 ? 'text-amber-300' : 'text-zinc-200'
                              }`}
                            >
                              {relay.dropped_frames}
                            </div>
                          </div>
                          <div>
                            <div class="text-zinc-400">{t('streams.relayReconnects')}</div>
                            <div class="font-mono-num mt-0.5 font-medium text-zinc-200">
                              {relay.reconnect_count}
                            </div>
                          </div>
                        </div>

                        <div class="flex items-center justify-between gap-2 text-[11px] text-zinc-400">
                          <span class="font-mono-num">{t('streams.relaySent', { bytes: formatBytes(relay.bytes_sent) })}</span>
                          {#if relay.queue_len > 0}
                            <span class="font-mono-num text-amber-300">{t('streams.relayQueue', { count: relay.queue_len })}</span>
                          {/if}
                        </div>

                        {#if relay.state === 'standby'}
                          <div
                            class="flex flex-col gap-2 rounded-lg border border-violet-500/25 bg-violet-500/10 px-2.5 py-2 text-[11px] text-violet-200"
                          >
                            <div class="flex items-start gap-1.5">
                              <Icon name="info" size={13} class="mt-0.5 shrink-0 text-violet-400" />
                              <span class="min-w-0 flex-1 break-words leading-snug">
                                {#if standbyOwnerKnown && typeof relay.active_stream_key_id === 'number'}
                                  {t('streams.standbyHint', {
                                    key: streamKeyLabel(relay.active_stream_key_id)
                                  })}
                                {:else}
                                  {t('streams.standbyHintUnknownKey')}
                                {/if}
                              </span>
                            </div>
                            {#if canManage}
                              <button
                                type="button"
                                disabled={settingCandidate}
                                onclick={() => handleSwitchCandidate(stream, relay)}
                                class="inline-flex min-h-[34px] w-full cursor-pointer items-center justify-center gap-1.5 rounded-lg bg-emerald-500 px-3 text-xs font-semibold whitespace-nowrap text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:cursor-not-allowed disabled:opacity-55 max-sm:min-h-[38px]"
                              >
                                <Icon name={settingCandidate ? 'spinner' : 'arrow-up'} size={13} />
                                <span>{t('streams.switchToThisKey')}</span>
                              </button>
                            {/if}
                          </div>
                        {/if}

                        {#if relay.state === 'awaiting_secret'}
                          <div
                            class="flex items-start gap-1.5 rounded-lg border border-sky-500/25 bg-sky-500/10 px-2.5 py-1.5 text-[11px] text-sky-200"
                          >
                            <Icon name="info" size={13} class="mt-0.5 shrink-0 text-sky-400" />
                            <span class="min-w-0 flex-1 break-words">
                              {#if canManage}
                                {t('streams.awaitingSecretOwner')}
                              {:else}
                                {t('streams.awaitingSecretOther')}
                              {/if}
                            </span>
                          </div>
                        {/if}

                        {#if relay.last_error || isStoppedError}
                          <div
                            title={relay.last_error || t('relay.autoReconnectStopped')}
                            class={`flex items-start gap-1.5 rounded-lg border px-2.5 py-1.5 text-[11px] ${
                              isReconnecting
                                ? 'border-amber-500/25 bg-amber-500/10 text-amber-200'
                                : 'border-rose-500/25 bg-rose-500/10 text-rose-300'
                            }`}
                          >
                            <Icon
                              name="alert"
                              size={13}
                              class={`mt-0.5 shrink-0 ${isReconnecting ? 'text-amber-400' : 'text-rose-400'}`}
                            />
                            <div class="min-w-0 flex-1 space-y-1">
                              {#if isStoppedError}
                                <div class="flex flex-wrap items-center gap-1">
                                  <span class="font-semibold text-rose-200">
                                    {t('relay.autoReconnectStopped')}
                                  </span>
                                  {#if errorClassBadge}
                                    <span
                                      class="inline-flex shrink-0 items-center rounded border border-rose-400/35 bg-rose-500/20 px-1.5 py-0 text-[10px] font-medium whitespace-nowrap text-rose-100"
                                    >
                                      {errorClassBadge.label}
                                    </span>
                                  {/if}
                                </div>
                              {/if}

                              {#if showPermanentHint}
                                <p class="break-words leading-snug text-rose-200/95">
                                  {relay.is_one_time
                                    ? t('relay.errorHint.permanentOneTime')
                                    : t('relay.errorHint.permanent')}
                                </p>
                              {/if}

                              {#if errorHint}
                                <p class="break-words font-medium leading-snug">{errorHint}</p>
                              {:else if showOneTimeFallbackHint}
                                <p class="break-words font-medium leading-snug text-rose-200/95">
                                  {t('relay.errorHint.oneTimeError')}
                                </p>
                              {/if}

                              {#if relay.last_error}
                                {#if errorHint || showPermanentHint || isStoppedError}
                                  <p
                                    class={`line-clamp-2 break-words font-mono text-[10px] leading-snug ${
                                      isReconnecting ? 'text-amber-300/75' : 'text-rose-300/75'
                                    }`}
                                  >
                                    {relay.last_error}
                                  </p>
                                {:else}
                                  <span class="line-clamp-2 break-words">{relay.last_error}</span>
                                {/if}
                              {/if}
                            </div>
                          </div>
                        {/if}
                      </div>

                      <div class="flex flex-col gap-2.5 border-t border-white/6 pt-3">
                        {#if canManage}
                          <div class="space-y-1.5">
                            <div class="flex items-center justify-between gap-2">
                              <span class="text-[11px] font-medium text-zinc-400">
                                {t('streams.broadcastModeLabel')}
                              </span>
                              {#if overriding}
                                <Icon name="spinner" size={12} class="text-amber-300" />
                              {/if}
                            </div>

                            <div
                              role="group"
                              aria-label={t('streams.broadcastModeGroupAria', {
                                key: streamLabel,
                                name: relay.name
                              })}
                              aria-busy={overriding}
                              class={`grid grid-cols-[minmax(0,1.45fr)_minmax(0,0.8fr)_minmax(0,0.8fr)] gap-1 rounded-xl border border-white/8 bg-zinc-950/70 p-1 ${
                                globallyDisabled ? 'opacity-55' : ''
                              }`}
                            >
                              <button
                                type="button"
                                disabled={globallyDisabled || overriding}
                                aria-pressed={!globallyDisabled && activeMode === 'default'}
                                onclick={() => selectBroadcastMode(stream, relay, 'default')}
                                class={`inline-flex min-h-[32px] cursor-pointer items-center justify-center rounded-lg border px-2 text-[11px] font-medium whitespace-nowrap transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed max-sm:min-h-[38px] ${
                                  !globallyDisabled && activeMode === 'default'
                                    ? bindingOn
                                      ? 'border-emerald-500/40 bg-emerald-500/18 text-emerald-200'
                                      : 'border-white/20 bg-zinc-800 text-zinc-100'
                                    : 'border-transparent text-zinc-400 hover:bg-white/5 hover:text-zinc-200'
                                }`}
                              >
                                <span class="truncate">{followDefaultLabel}</span>
                              </button>

                              <button
                                type="button"
                                disabled={globallyDisabled || overriding}
                                aria-pressed={!globallyDisabled && activeMode === 'on'}
                                onclick={() => selectBroadcastMode(stream, relay, 'on')}
                                class={`inline-flex min-h-[32px] cursor-pointer items-center justify-center rounded-lg border px-2 text-[11px] font-medium whitespace-nowrap transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-amber-400/70 disabled:cursor-not-allowed max-sm:min-h-[38px] ${
                                  !globallyDisabled && activeMode === 'on'
                                    ? 'border-amber-500/45 bg-amber-500/20 text-amber-200'
                                    : 'border-transparent text-zinc-400 hover:bg-white/5 hover:text-zinc-200'
                                }`}
                              >
                                {t('streams.modeOn')}
                              </button>

                              <button
                                type="button"
                                disabled={globallyDisabled || overriding}
                                aria-pressed={!globallyDisabled && activeMode === 'off'}
                                onclick={() => selectBroadcastMode(stream, relay, 'off')}
                                class={`inline-flex min-h-[32px] cursor-pointer items-center justify-center rounded-lg border px-2 text-[11px] font-medium whitespace-nowrap transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-amber-400/70 disabled:cursor-not-allowed max-sm:min-h-[38px] ${
                                  !globallyDisabled && activeMode === 'off'
                                    ? 'border-amber-500/45 bg-amber-500/20 text-amber-200'
                                    : 'border-transparent text-zinc-400 hover:bg-white/5 hover:text-zinc-200'
                                }`}
                              >
                                {t('streams.modeOff')}
                              </button>
                            </div>

                            {#if globallyDisabled}
                              <p class="flex items-start gap-1 text-[11px] leading-snug text-zinc-400">
                                <Icon name="info" size={12} class="mt-0.5 shrink-0 text-zinc-500" />
                                <span>{t('streams.globallyDisabledHint')}</span>
                              </p>
                            {/if}
                          </div>

                          <div class="flex items-center justify-end">
                            <button
                              type="button"
                              disabled={restarting ||
                                globallyDisabled ||
                                !effectiveOn ||
                                relay.state === 'disabled' ||
                                relay.stream_secret === '' ||
                                relay.state === 'awaiting_secret' ||
                                relay.state === 'standby'}
                              title={relay.state === 'standby'
                                ? t('streams.standbyRestartTooltip')
                                : globallyDisabled
                                  ? t('streams.globallyDisabledTooltip')
                                  : !effectiveOn || relay.state === 'disabled'
                                    ? t('streams.disabledRestartTooltip')
                                    : relay.stream_secret === '' || relay.state === 'awaiting_secret'
                                      ? t('streams.secretNotSetTooltip')
                                      : undefined}
                              onclick={() => requestRestartRelay(stream, relay)}
                              class="inline-flex min-h-[34px] cursor-pointer items-center justify-center gap-1.5 rounded-lg border border-white/10 bg-zinc-800/90 px-2.5 text-xs font-medium whitespace-nowrap text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-45 max-sm:min-h-[40px] max-sm:w-full"
                            >
                              <Icon name={restarting ? 'spinner' : 'refresh'} size={13} />
                              <span>{t('streams.forceReconnect')}</span>
                            </button>
                          </div>
                        {:else}
                          <div class="flex min-w-0 flex-wrap items-center gap-2 text-xs">
                            <span
                              title={globallyDisabled ? t('streams.globallyDisabledTooltip') : undefined}
                              class={`inline-flex shrink-0 items-center rounded-md border px-2 py-0.5 text-[11px] font-medium whitespace-nowrap ${
                                globallyDisabled || !effectiveOn
                                  ? 'border-white/10 bg-zinc-800/80 text-zinc-400'
                                  : hasOverride
                                    ? 'border-amber-500/35 bg-amber-500/12 text-amber-300'
                                    : 'border-emerald-500/25 bg-emerald-500/10 text-emerald-300'
                              }`}
                            >
                              {globallyDisabled
                                ? t('streams.globallyDisabledLabel')
                                : hasOverride
                                  ? relay.live_override === true
                                    ? t('streams.liveOverrideOnBadge')
                                    : t('streams.liveOverrideOffBadge')
                                  : followDefaultLabel}
                            </span>
                            <span class="inline-flex items-center gap-1 text-zinc-400">
                              <Icon name="lock" size={12} class="shrink-0" />
                              <span>{t('streams.ownedByOther')}</span>
                            </span>
                          </div>
                        {/if}
                      </div>
                    </div>
                  {/each}
                </div>
              {/if}
            </div>
          {/if}
        </Card>
      {/each}
    </div>
  {/if}
</div>

<!-- Preview Modal -->
<Modal
  open={previewStream !== null}
  title={previewStream
    ? t('streams.previewTitle', { name: previewStream.title || maskSecret(previewStream.stream_key) })
    : t('streams.previewTitleFallback')}
  description={previewStream ? `${previewStream.app}/${maskSecret(previewStream.stream_key)}` : undefined}
  size="xl"
  onclose={() => (previewStream = null)}
>
  {#if previewStream}
    <FlvPlayer
      app={previewStream.app}
      streamKey={previewStream.stream_key}
      videoCodec={previewStream.video_codec}
    />
  {/if}
</Modal>

<!-- Kick Confirm Dialog -->
<ConfirmDialog
  open={kickTarget !== null}
  title={t('streams.kickTitle')}
  message={kickTarget
    ? t('streams.kickMessage', {
        name: kickTarget.title || maskSecret(kickTarget.stream_key),
        path: `${kickTarget.app}/${maskSecret(kickTarget.stream_key)}`
      })
    : ''}
  confirmLabel={t('streams.kickConfirm')}
  busy={kicking}
  onconfirm={confirmKick}
  oncancel={() => {
    if (!kicking) kickTarget = null;
  }}
/>

<!-- Shared Relay Restart Confirm Dialog -->
<ConfirmDialog
  open={sharedRelayConfirm !== null}
  title={t('streams.sharedConfirmRestartTitle')}
  message={sharedRelayConfirm
    ? t('streams.sharedConfirmRestartMsg', {
        name: sharedRelayConfirm.relay.name,
        keys: boundKeysTitle(sharedRelayConfirm.otherLiveIds)
      })
    : ''}
  confirmLabel={t('streams.sharedConfirmRestartBtn')}
  tone="warning"
  busy={sharedConfirmBusy}
  onconfirm={() => {
    if (!sharedRelayConfirm) return;
    executeRestartRelay(sharedRelayConfirm.stream, sharedRelayConfirm.relay);
  }}
  oncancel={() => {
    if (!sharedConfirmBusy) sharedRelayConfirm = null;
  }}
/>

<!-- Broadcast Setup Wizard -->
<BroadcastWizard
  open={wizardOpen}
  initialKeyId={wizardKeyId}
  onclose={() => {
    wizardOpen = false;
    wizardKeyId = null;
  }}
/>
