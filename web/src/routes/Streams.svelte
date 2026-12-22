<script lang="ts">
  import { onMount } from 'svelte';
  import Card from '../lib/components/Card.svelte';
  import ConfirmDialog from '../lib/components/ConfirmDialog.svelte';
  import FlvPlayer from '../lib/components/FlvPlayer.svelte';
  import Icon from '../lib/components/Icon.svelte';
  import Modal from '../lib/components/Modal.svelte';
  import PlatformBadge from '../lib/components/PlatformBadge.svelte';
  import StatusBadge from '../lib/components/StatusBadge.svelte';
  import Toggle from '../lib/components/Toggle.svelte';
  import {
    computeUptimeSeconds,
    formatBitrate,
    formatBytes,
    formatUptime,
    maskSecret,
    relayErrorHint
  } from '../lib/format';
  import { authStore } from '../lib/stores/auth.svelte';
  import { relaysStore } from '../lib/stores/relays.svelte';
  import { router } from '../lib/stores/router.svelte';
  import { streamsStore } from '../lib/stores/streams.svelte';
  import { toast } from '../lib/stores/toast.svelte';
  import type { Relay, Stream } from '../lib/types';

  type SharedRelayAction =
    | {
        kind: 'toggle';
        stream: Stream;
        relay: Relay;
        nextEnabled: boolean;
        otherLiveIds: number[];
      }
    | {
        kind: 'restart';
        stream: Stream;
        relay: Relay;
        otherLiveIds: number[];
      };

  let nowMs = $state(Date.now());
  let previewStream = $state<Stream | null>(null);
  let kickTarget = $state<Stream | null>(null);
  let kicking = $state(false);
  let sharedRelayConfirm = $state<SharedRelayAction | null>(null);
  let collapsedIds = $state<Record<number, boolean>>({});

  const sharedConfirmBusy = $derived(
    sharedRelayConfirm
      ? sharedRelayConfirm.kind === 'toggle'
        ? relaysStore.isToggling(sharedRelayConfirm.relay.id)
        : relaysStore.isRestarting(sharedRelayConfirm.relay.id)
      : false
  );

  onMount(() => {
    streamsStore.fetch();
    const timer = setInterval(() => {
      nowMs = Date.now();
    }, 1000);
    return () => clearInterval(timer);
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
      toast.success(`已踢出推流「${target.title || maskSecret(target.stream_key)}」`);
      kickTarget = null;
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '踢出推流失敗');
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
    return `金鑰 #${keyId}`;
  }

  function boundKeysTitle(ids: number[]): string {
    return ids.map((id) => streamKeyLabel(id)).join('、');
  }

  function otherLiveBoundKeyIds(stream: Stream, relay: Relay): number[] {
    return boundKeyIds(relay).filter(
      (id) => id !== stream.stream_key_id && streamsStore.items.some((s) => s.stream_key_id === id)
    );
  }

  function requestToggleRelay(stream: Stream, relay: Relay, nextEnabled: boolean) {
    if (!canManageRelay(relay)) return;
    const otherLiveIds = otherLiveBoundKeyIds(stream, relay);
    if (otherLiveIds.length > 0) {
      sharedRelayConfirm = { kind: 'toggle', stream, relay, nextEnabled, otherLiveIds };
      return;
    }
    executeToggleRelay(stream, relay, nextEnabled);
  }

  async function executeToggleRelay(stream: Stream, relay: Relay, nextEnabled: boolean) {
    const affectsOtherLive = otherLiveBoundKeyIds(stream, relay).length > 0;
    const affectedLiveCount = boundKeyIds(relay).filter((id) =>
      streamsStore.items.some((s) => s.stream_key_id === id)
    ).length;
    try {
      const updated = await relaysStore.toggle(relay.id, nextEnabled);
      if (affectsOtherLive) {
        toast.success(
          updated.is_enabled
            ? `已啟用共享轉推「${relay.name}」（套用至 ${affectedLiveCount} 把直播中的金鑰）`
            : `已停用共享轉推「${relay.name}」（套用至 ${affectedLiveCount} 把直播中的金鑰）`
        );
      } else {
        toast.success(
          updated.is_enabled ? `已啟用轉推「${relay.name}」` : `已停用轉推「${relay.name}」`
        );
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '切換轉推狀態失敗');
    } finally {
      if (sharedRelayConfirm?.kind === 'toggle' && sharedRelayConfirm.relay.id === relay.id) {
        sharedRelayConfirm = null;
      }
    }
  }

  function requestRestartRelay(stream: Stream, relay: Relay) {
    if (!canManageRelay(relay)) return;
    const otherLiveIds = otherLiveBoundKeyIds(stream, relay);
    if (otherLiveIds.length > 0) {
      sharedRelayConfirm = { kind: 'restart', stream, relay, otherLiveIds };
      return;
    }
    executeRestartRelay(stream, relay);
  }

  async function executeRestartRelay(stream: Stream, relay: Relay) {
    const affectsOtherLive = otherLiveBoundKeyIds(stream, relay).length > 0;
    const affectedLiveCount = boundKeyIds(relay).filter((id) =>
      streamsStore.items.some((s) => s.stream_key_id === id)
    ).length;
    try {
      const res = await relaysStore.restart(relay.id);
      if (res.restarted) {
        toast.success(
          affectsOtherLive
            ? `已觸發共享轉推「${relay.name}」強制重連（套用至 ${affectedLiveCount} 把直播中的金鑰）`
            : `已觸發「${relay.name}」強制重連`
        );
      } else {
        toast.warning(`「${relay.name}」目前未在線或已停用，未執行重連`);
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '強制重連失敗');
    } finally {
      if (sharedRelayConfirm?.kind === 'restart' && sharedRelayConfirm.relay.id === relay.id) {
        sharedRelayConfirm = null;
      }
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
      <h1 class="text-2xl font-semibold tracking-tight text-zinc-50">活躍串流</h1>
      <p class="mt-1 text-sm text-zinc-400">
        即時預覽畫面、監控轉推健康度，並支援直播中熱切換開關與強制重連。
      </p>
    </div>

    <div class="flex items-center justify-end gap-2">
      <button
        type="button"
        onclick={() => streamsStore.fetch()}
        disabled={streamsStore.loading}
        class="inline-flex min-h-[38px] cursor-pointer items-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900/80 px-3.5 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50 max-sm:min-h-[40px]"
      >
        <Icon name={streamsStore.loading ? 'spinner' : 'refresh'} size={14} />
        <span>重新整理</span>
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
        <span>重試</span>
      </button>
    </div>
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
        <h2 class="text-base font-semibold text-zinc-100">目前沒有進行中的串流</h2>
        <p class="mt-2 max-w-md text-sm leading-relaxed text-zinc-400">
          當推流端（如 OBS）開始推流至此伺服器時，畫面與各平台轉推控制器會自動出現在這裡。
        </p>
        <button
          type="button"
          onclick={() => router.navigate('/stream-keys')}
          class="mt-6 inline-flex min-h-[42px] cursor-pointer items-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400"
        >
          <Icon name="keys" size={16} />
          <span>前往推流金鑰與轉推</span>
        </button>
      </div>
    </Card>
  {:else}
    <div class="space-y-5">
      {#each streamsStore.items as stream (stream.id)}
        {const uptime = $derived(computeUptimeSeconds(stream.started_at, nowMs, stream.uptime_seconds))}
        {const isExpanded = $derived(!collapsedIds[stream.id])}
        {const connectedCount = $derived(stream.relays.filter((r) => r.state === 'connected').length)}

        <Card padding="p-0" class="overflow-hidden">
          <!-- Stream Header -->
          <div class="border-b border-white/8 p-5 sm:p-6">
            <div class="flex flex-col gap-4 lg:flex-row lg:items-start lg:justify-between">
              <div class="min-w-0 space-y-2">
                <div class="flex flex-wrap items-center gap-2.5">
                  <span class="inline-flex items-center gap-1.5 rounded-full border border-emerald-500/35 bg-emerald-500/12 px-2.5 py-0.5 text-xs font-semibold text-emerald-300">
                    <span class="relative inline-flex h-2 w-2 items-center justify-center" aria-hidden="true">
                      <span class="animate-live-ping absolute inline-flex h-full w-full rounded-full bg-emerald-400"></span>
                      <span class="relative inline-flex h-1.5 w-1.5 rounded-full bg-emerald-400"></span>
                    </span>
                    LIVE
                  </span>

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
              <div class="flex w-full flex-wrap items-center gap-2 lg:w-auto lg:shrink-0">
                <button
                  type="button"
                  onclick={() => (previewStream = stream)}
                  class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1.5 rounded-xl bg-emerald-500 px-3.5 text-xs font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 max-sm:flex-1"
                >
                  <Icon name="play" size={14} />
                  <span>預覽</span>
                </button>
                <button
                  type="button"
                  onclick={() => (kickTarget = stream)}
                  class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-rose-500/30 bg-rose-500/10 px-3.5 text-xs font-medium text-rose-200 transition-colors hover:border-rose-400/50 hover:bg-rose-500/20 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400 max-sm:flex-1"
                >
                  <Icon name="stop" size={14} />
                  <span>踢出推流</span>
                </button>
                <button
                  type="button"
                  onclick={() => toggleCollapse(stream.id)}
                  aria-expanded={isExpanded}
                  class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1 rounded-xl border border-white/10 bg-zinc-900/80 px-3 text-xs font-medium text-zinc-300 transition-colors hover:border-white/20 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:w-full"
                >
                  <span>轉推 ({connectedCount}/{stream.relays.length})</span>
                  <Icon
                    name="chevron-right"
                    size={14}
                    class={`transition-transform duration-150 ${isExpanded ? 'rotate-90' : ''}`}
                  />
                </button>
              </div>
            </div>

            <!-- Metrics Strip -->
            <div class="mt-5 grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-6">
              <div class="rounded-xl border border-white/6 bg-zinc-950/50 px-3 py-2.5">
                <div class="text-[11px] text-zinc-400">入站碼率</div>
                <div class="font-mono-num mt-0.5 text-sm font-semibold text-sky-300">
                  {formatBitrate(stream.bitrate_kbps)}
                </div>
              </div>
              <div class="rounded-xl border border-white/6 bg-zinc-950/50 px-3 py-2.5">
                <div class="text-[11px] text-zinc-400">影格率 FPS</div>
                <div class="font-mono-num mt-0.5 text-sm font-semibold text-zinc-100">
                  {stream.fps > 0 ? stream.fps.toFixed(1) : '—'}
                </div>
              </div>
              <div class="rounded-xl border border-white/6 bg-zinc-950/50 px-3 py-2.5">
                <div class="text-[11px] text-zinc-400">預覽觀看</div>
                <div class="font-mono-num mt-0.5 text-sm font-semibold text-zinc-100">
                  {stream.viewers}
                </div>
              </div>
              <div class="rounded-xl border border-white/6 bg-zinc-950/50 px-3 py-2.5">
                <div class="text-[11px] text-zinc-400">持續時間</div>
                <div class="font-mono-num mt-0.5 text-sm font-semibold text-zinc-100">
                  {formatUptime(uptime)}
                </div>
              </div>
              <div class="rounded-xl border border-white/6 bg-zinc-950/50 px-3 py-2.5">
                <div class="text-[11px] text-zinc-400">累計接收</div>
                <div class="font-mono-num mt-0.5 text-sm font-semibold text-zinc-200">
                  {formatBytes(stream.bytes_in)}
                </div>
              </div>
              <div class="rounded-xl border border-white/6 bg-zinc-950/50 px-3 py-2.5">
                <div class="text-[11px] text-zinc-400">推流來源 IP</div>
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
                  <span>此串流金鑰尚未設定任何轉推目標。</span>
                  <button
                    type="button"
                    onclick={() => router.navigate('/stream-keys')}
                    class="inline-flex min-h-[34px] cursor-pointer items-center gap-1.5 rounded-lg border border-white/12 bg-zinc-800 px-3 text-xs font-medium text-zinc-100 hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
                  >
                    <Icon name="plus" size={13} />
                    <span>前往新增轉推</span>
                  </button>
                </div>
              {:else}
                <div class="grid grid-cols-1 gap-3.5 md:grid-cols-2 xl:grid-cols-3">
                  {#each stream.relays as relay (relay.id)}
                    {const toggling = $derived(relaysStore.isToggling(relay.id))}
                    {const restarting = $derived(relaysStore.isRestarting(relay.id))}
                    {const relayBoundIds = $derived(boundKeyIds(relay))}
                    {const isSharedRelay = $derived(
                      relayBoundIds.length > 1 ||
                        relayBoundIds.some((id) => id !== stream.stream_key_id)
                    )}
                    {const canManage = $derived(canManageRelay(relay))}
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
                                  title={`已綁定：${boundKeysTitle(relayBoundIds)}`}
                                  class="inline-flex shrink-0 items-center gap-1 rounded-md border border-violet-500/30 bg-violet-500/10 px-1.5 py-0.5 text-[10px] font-medium whitespace-nowrap text-violet-300"
                                >
                                  <Icon name="link" size={10} />
                                  <span>共享 · {relayBoundIds.length} 把金鑰</span>
                                  <span class="sr-only">，已綁定：{boundKeysTitle(relayBoundIds)}</span>
                                </span>
                              {/if}
                              {#if relay.is_one_time}
                                <span
                                  class="inline-flex shrink-0 items-center rounded-md border border-sky-500/30 bg-sky-500/10 px-1.5 py-0.5 text-[10px] font-medium whitespace-nowrap text-sky-300"
                                >
                                  一次性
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
                          <StatusBadge state={relay.state} />
                        </div>

                        <div class="grid grid-cols-3 gap-2 rounded-lg border border-white/6 bg-zinc-950/60 px-2.5 py-2 text-[11px]">
                          <div>
                            <div class="text-zinc-400">出站碼率</div>
                            <div class="font-mono-num mt-0.5 font-medium text-purple-300">
                              {formatBitrate(relay.bitrate_kbps)}
                            </div>
                          </div>
                          <div>
                            <div class="text-zinc-400">丟包</div>
                            <div
                              class={`font-mono-num mt-0.5 font-medium ${
                                relay.dropped_frames > 0 ? 'text-amber-300' : 'text-zinc-200'
                              }`}
                            >
                              {relay.dropped_frames}
                            </div>
                          </div>
                          <div>
                            <div class="text-zinc-400">重連</div>
                            <div class="font-mono-num mt-0.5 font-medium text-zinc-200">
                              {relay.reconnect_count}
                            </div>
                          </div>
                        </div>

                        <div class="flex items-center justify-between gap-2 text-[11px] text-zinc-400">
                          <span class="font-mono-num">已傳送 {formatBytes(relay.bytes_sent)}</span>
                          {#if relay.queue_len > 0}
                            <span class="font-mono-num text-amber-300">佇列 {relay.queue_len}</span>
                          {/if}
                        </div>

                        {#if relay.state === 'awaiting_secret'}
                          <div
                            class="flex items-start gap-1.5 rounded-lg border border-sky-500/25 bg-sky-500/10 px-2.5 py-1.5 text-[11px] text-sky-200"
                          >
                            <Icon name="info" size={13} class="mt-0.5 shrink-0 text-sky-400" />
                            <span class="min-w-0 flex-1 break-words">
                              {#if canManage}
                                尚未設定本次串流碼，請至「推流金鑰與轉推」設定後才會開始轉推。
                              {:else}
                                尚未設定本次串流碼，需由目標擁有者設定後才會開始轉推。
                              {/if}
                            </span>
                          </div>
                        {/if}

                        {#if relay.last_error}
                          {const errorHint = $derived(relayErrorHint(relay.last_error))}
                          <div
                            title={relay.last_error}
                            class="flex items-start gap-1.5 rounded-lg border border-rose-500/25 bg-rose-500/10 px-2.5 py-1.5 text-[11px] text-rose-300"
                          >
                            <Icon name="alert" size={13} class="mt-0.5 shrink-0 text-rose-400" />
                            <div class="min-w-0 flex-1">
                              {#if errorHint}
                                <p class="break-words font-medium leading-snug">{errorHint}</p>
                                <p class="mt-1 line-clamp-2 break-words font-mono text-[10px] leading-snug text-rose-300/70">{relay.last_error}</p>
                              {:else}
                                <span class="line-clamp-2 break-words">{relay.last_error}</span>
                              {/if}
                            </div>
                          </div>
                        {/if}
                      </div>

                      <div class="flex items-center justify-between gap-2 border-t border-white/6 pt-3">
                        {#if canManage}
                          <div class="flex items-center gap-2">
                            <Toggle
                              size="sm"
                              checked={relay.is_enabled}
                              loading={toggling}
                              label={`即時切換「${relay.name}」轉推`}
                              onchange={(next) => requestToggleRelay(stream, relay, next)}
                            />
                            <span class="text-xs text-zinc-300">
                              {relay.is_enabled ? '轉推開啟' : '已停用'}
                            </span>
                          </div>

                          <button
                            type="button"
                            disabled={restarting || !relay.is_enabled || relay.stream_secret === '' || relay.state === 'awaiting_secret'}
                            title={relay.stream_secret === '' || relay.state === 'awaiting_secret'
                              ? '尚未設定本次串流碼'
                              : undefined}
                            onclick={() => requestRestartRelay(stream, relay)}
                            class="inline-flex min-h-[34px] cursor-pointer items-center gap-1.5 rounded-lg border border-white/10 bg-zinc-800/90 px-2.5 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-45 max-sm:min-h-[40px]"
                          >
                            <Icon name={restarting ? 'spinner' : 'refresh'} size={13} />
                            <span>強制重連</span>
                          </button>
                        {:else}
                          <div class="flex min-w-0 flex-wrap items-center gap-2 text-xs">
                            <span
                              class={`inline-flex shrink-0 items-center rounded-md border px-2 py-0.5 text-[11px] font-medium whitespace-nowrap ${
                                relay.is_enabled
                                  ? 'border-emerald-500/25 bg-emerald-500/10 text-emerald-300'
                                  : 'border-white/10 bg-zinc-800/80 text-zinc-400'
                              }`}
                            >
                              {relay.is_enabled ? '轉推開啟' : '已停用'}
                            </span>
                            <span class="inline-flex items-center gap-1 text-zinc-400">
                              <Icon name="lock" size={12} class="shrink-0" />
                              <span>由其他使用者擁有</span>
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
  title={previewStream ? `即時預覽：${previewStream.title || maskSecret(previewStream.stream_key)}` : '即時預覽'}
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
  title="確認踢出推流"
  message={kickTarget
    ? `確定要踢出「${kickTarget.title || maskSecret(kickTarget.stream_key)}」（${kickTarget.app}/${maskSecret(kickTarget.stream_key)}）嗎？這會立即中斷 RTMP 來源連線與所有轉推工作。`
    : ''}
  confirmLabel="踢出推流"
  busy={kicking}
  onconfirm={confirmKick}
  oncancel={() => {
    if (!kicking) kickTarget = null;
  }}
/>

<!-- Shared Relay Toggle / Restart Confirm Dialog -->
<ConfirmDialog
  open={sharedRelayConfirm !== null}
  title={sharedRelayConfirm?.kind === 'restart'
    ? '確認強制重連共享轉推目標'
    : sharedRelayConfirm?.nextEnabled
      ? '確認啟用共享轉推目標'
      : '確認停用共享轉推目標'}
  message={sharedRelayConfirm
    ? sharedRelayConfirm.kind === 'restart'
      ? `「${sharedRelayConfirm.relay.name}」為共享轉推目標，強制重連會套用到全部已綁定的直播金鑰（同時影響：${boundKeysTitle(sharedRelayConfirm.otherLiveIds)}），讓這些串流的該平台輸出一起重新連線，確定要繼續嗎？`
      : sharedRelayConfirm.nextEnabled
        ? `「${sharedRelayConfirm.relay.name}」為共享轉推目標，此操作會套用到全部已綁定的直播金鑰（同時影響：${boundKeysTitle(sharedRelayConfirm.otherLiveIds)}）。啟用後將同時啟動這些串流的該平台轉推輸出，確定要繼續嗎？`
        : `「${sharedRelayConfirm.relay.name}」為共享轉推目標，此操作會套用到全部已綁定的直播金鑰（同時影響：${boundKeysTitle(sharedRelayConfirm.otherLiveIds)}）。停用後將立即停止這些串流的該平台轉推輸出，確定要繼續嗎？`
    : ''}
  confirmLabel={sharedRelayConfirm?.kind === 'restart'
    ? '確認重連'
    : sharedRelayConfirm?.nextEnabled
      ? '啟用共享轉推'
      : '停用共享轉推'}
  tone="warning"
  busy={sharedConfirmBusy}
  onconfirm={() => {
    if (!sharedRelayConfirm) return;
    if (sharedRelayConfirm.kind === 'toggle') {
      executeToggleRelay(
        sharedRelayConfirm.stream,
        sharedRelayConfirm.relay,
        sharedRelayConfirm.nextEnabled
      );
    } else {
      executeRestartRelay(sharedRelayConfirm.stream, sharedRelayConfirm.relay);
    }
  }}
  oncancel={() => {
    if (!sharedConfirmBusy) sharedRelayConfirm = null;
  }}
/>
