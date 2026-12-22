<script lang="ts">
  import { onMount } from 'svelte';
  import BandwidthChart from '../lib/components/BandwidthChart.svelte';
  import Card from '../lib/components/Card.svelte';
  import Icon from '../lib/components/Icon.svelte';
  import PlatformBadge from '../lib/components/PlatformBadge.svelte';
  import {
    computeUptimeSeconds,
    formatBitrate,
    formatLatencyMs,
    formatMbps,
    formatShortTime,
    formatUptimeClock,
    maskSecret
  } from '../lib/format';
  import { authStore } from '../lib/stores/auth.svelte';
  import { router } from '../lib/stores/router.svelte';
  import { statsStore } from '../lib/stores/stats.svelte';
  import { streamsStore } from '../lib/stores/streams.svelte';
  import { RELAY_STATE_META } from '../lib/types';

  let nowMs = $state(Date.now());

  onMount(() => {
    streamsStore.fetch();
    const timer = setInterval(() => {
      nowMs = Date.now();
    }, 1000);
    return () => clearInterval(timer);
  });

  const activeStreams = $derived(streamsStore.items);
  const inboundMbpsText = $derived(formatMbps(statsStore.inboundBps));
  const outboundMbpsText = $derived(formatMbps(statsStore.outboundBps));
  const inboundKbps = $derived(Math.round(statsStore.inboundBps / 1000));
  const outboundKbps = $derived(Math.round(statsStore.outboundBps / 1000));
  const httpSummary = $derived(statsStore.http);
  const httpHasSamples = $derived(httpSummary !== null && httpSummary.requests > 0);
  const httpWindowLabel = $derived.by(() => {
    const secs = httpSummary?.window_seconds ?? 300;
    if (secs >= 60 && secs % 60 === 0) return `${secs / 60} 分鐘`;
    return `${secs} 秒`;
  });
</script>

<div class="space-y-6">
  <!-- Header -->
  <div class="flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between">
    <div>
      <h1 class="text-2xl font-semibold tracking-tight text-zinc-50">總覽</h1>
      <p class="mt-1 text-sm text-zinc-400">即時監控 RTMP 推流狀態、頻寬與多平台轉推健康度。</p>
    </div>

    <div class="flex items-center justify-between gap-2.5 text-xs text-zinc-400 sm:justify-end">
      {#if statsStore.lastMessageAt}
        <span class="font-mono-num">
          最後更新 {formatShortTime(statsStore.lastMessageAt)}
        </span>
      {/if}
      <button
        type="button"
        onclick={() => streamsStore.fetch()}
        disabled={streamsStore.loading}
        class="inline-flex min-h-[38px] shrink-0 cursor-pointer items-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900/80 px-3.5 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50 max-sm:min-h-[40px]"
      >
        <Icon name={streamsStore.loading ? 'spinner' : 'refresh'} size={14} />
        <span>重新整理</span>
      </button>
    </div>
  </div>

  <!-- Error State -->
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

  <!-- KPI Grid -->
  <section aria-label="關鍵指標" class="grid grid-cols-2 gap-3 sm:gap-4 xl:grid-cols-4">
    <!-- Active Streams -->
    <Card padding="p-3.5 sm:p-5">
      <div class="flex items-center justify-between gap-2">
        <span class="truncate text-xs font-medium text-zinc-300 sm:text-sm">活躍推流數</span>
        <div
          class="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-emerald-500/25 bg-emerald-500/10 text-emerald-400 sm:h-8 sm:w-8"
        >
          <Icon name="streams" size={15} />
        </div>
      </div>
      {#if streamsStore.loading && !streamsStore.loaded}
        <div class="mt-2.5 h-8 w-14 animate-pulse rounded-lg bg-zinc-800 sm:w-16"></div>
      {:else}
        <div class="font-mono-num mt-2 text-2xl font-semibold tracking-tight text-zinc-50 sm:mt-2.5 sm:text-3xl">
          {activeStreams.length}
        </div>
      {/if}
      <div class="mt-1.5 flex items-center gap-2 text-[11px] text-zinc-400 sm:mt-2 sm:text-xs">
        <span class="font-mono-num truncate">觀看人數 {statsStore.totalViewers}</span>
      </div>
    </Card>

    <!-- Active Relays -->
    <Card padding="p-3.5 sm:p-5">
      <div class="flex items-center justify-between gap-2">
        <span class="truncate text-xs font-medium text-zinc-300 sm:text-sm">運行中轉推</span>
        <div
          class="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-white/10 bg-zinc-800/80 text-zinc-200 sm:h-8 sm:w-8"
        >
          <Icon name="share" size={15} />
        </div>
      </div>
      {#if streamsStore.loading && !streamsStore.loaded}
        <div class="mt-2.5 h-8 w-16 animate-pulse rounded-lg bg-zinc-800 sm:w-20"></div>
      {:else}
        <div class="font-mono-num mt-2 flex flex-wrap items-baseline gap-x-1.5 text-2xl font-semibold tracking-tight text-zinc-50 sm:mt-2.5 sm:text-3xl">
          <span>{statsStore.connectedRelayCount}</span>
          <span class="text-xs font-normal text-zinc-400 sm:text-sm">/ {statsStore.configuredRelayCount}</span>
        </div>
      {/if}
      <div class="mt-1.5 flex flex-wrap items-center gap-x-2 text-[11px] text-zinc-400 sm:mt-2 sm:text-xs">
        <span class="font-mono-num">已設 {statsStore.configuredRelayCount}</span>
        {#if statsStore.errorRelayCount > 0}
          <span class="font-mono-num text-rose-300">異常 {statsStore.errorRelayCount}</span>
        {/if}
      </div>
    </Card>

    <!-- Inbound Bandwidth -->
    <Card padding="p-3.5 sm:p-5">
      <div class="flex items-center justify-between gap-2">
        <span class="flex min-w-0 items-center gap-1.5 text-xs font-medium text-zinc-300 sm:gap-2 sm:text-sm">
          <span class="h-2 w-2 shrink-0 rounded-full bg-sky-400" aria-hidden="true"></span>
          <span class="truncate">入站頻寬</span>
        </span>
        <div
          class="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-sky-500/20 bg-sky-500/10 text-sky-400 sm:h-8 sm:w-8"
        >
          <Icon name="arrow-down" size={15} />
        </div>
      </div>
      <div class="font-mono-num mt-2 flex flex-wrap items-baseline gap-x-1.5 text-2xl font-semibold tracking-tight text-zinc-50 sm:mt-2.5 sm:text-3xl">
        <span>{inboundMbpsText}</span>
        <span class="text-xs font-normal text-zinc-400 sm:text-sm">Mbps</span>
      </div>
      <div class="mt-1.5 truncate text-[11px] text-zinc-400 sm:mt-2 sm:text-xs">
        <span class="font-mono-num">{inboundKbps.toLocaleString('en-US')} kbps</span>
        <span class="max-sm:hidden"> 來源合計</span>
      </div>
    </Card>

    <!-- Outbound Bandwidth -->
    <Card padding="p-3.5 sm:p-5">
      <div class="flex items-center justify-between gap-2">
        <span class="flex min-w-0 items-center gap-1.5 text-xs font-medium text-zinc-300 sm:gap-2 sm:text-sm">
          <span class="h-2 w-2 shrink-0 rounded-full bg-purple-400" aria-hidden="true"></span>
          <span class="truncate">出站頻寬</span>
        </span>
        <div
          class="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-purple-500/20 bg-purple-500/10 text-purple-400 sm:h-8 sm:w-8"
        >
          <Icon name="arrow-up" size={15} />
        </div>
      </div>
      <div class="font-mono-num mt-2 flex flex-wrap items-baseline gap-x-1.5 text-2xl font-semibold tracking-tight text-zinc-50 sm:mt-2.5 sm:text-3xl">
        <span>{outboundMbpsText}</span>
        <span class="text-xs font-normal text-zinc-400 sm:text-sm">Mbps</span>
      </div>
      <div class="mt-1.5 flex flex-wrap items-center gap-x-1.5 text-[11px] text-zinc-400 sm:mt-2 sm:text-xs">
        <span class="font-mono-num">
          丟包
          <span class={statsStore.totalDroppedFrames > 0 ? 'text-amber-300' : 'text-zinc-300'}>
            {statsStore.totalDroppedFrames.toLocaleString('en-US')}
          </span>
        </span>
        <span class="text-zinc-600 max-sm:hidden">|</span>
        <span class="font-mono-num max-sm:hidden">{outboundKbps.toLocaleString('en-US')} kbps</span>
      </div>
    </Card>
  </section>

  <!-- Bandwidth Chart -->
  <Card padding="p-5 sm:p-6">
    <div class="mb-4 flex flex-wrap items-center justify-between gap-2">
      <div>
        <h2 class="text-base font-semibold tracking-tight text-zinc-50">即時頻寬監控</h2>
        <p class="mt-0.5 text-xs text-zinc-400">每秒更新，保留最近 60 至 90 秒滾動紀錄</p>
      </div>
    </div>
    <BandwidthChart
      samples={statsStore.samples}
      connected={statsStore.status === 'connected'}
    />
  </Card>

  <!-- HTTP API Latency Summary (admin only: the summary is only broadcast to admin sockets) -->
  {#if authStore.isAdmin}
  <Card padding="p-5 sm:p-6">
    <div class="mb-4 flex flex-wrap items-center justify-between gap-2.5">
      <div>
        <h2 class="text-base font-semibold tracking-tight text-zinc-50">HTTP API 延遲</h2>
        <p class="mt-0.5 text-xs text-zinc-400">近 {httpWindowLabel} · 僅計 API 請求</p>
      </div>
      {#if authStore.isAdmin}
        <button
          type="button"
          onclick={() => router.navigate('/access-log')}
          class="inline-flex min-h-[34px] shrink-0 cursor-pointer items-center gap-1 rounded-xl border border-white/10 bg-zinc-900/80 px-3 text-xs font-medium text-zinc-200 transition-colors hover:border-emerald-500/35 hover:bg-emerald-500/10 hover:text-emerald-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
        >
          <span>查看存取日誌</span>
          <Icon name="chevron-right" size={14} />
        </button>
      {/if}
    </div>

    <div class="grid grid-cols-2 gap-2.5 sm:grid-cols-3 lg:grid-cols-5">
      <div class="min-w-0 rounded-xl border border-white/6 bg-zinc-950/55 px-3.5 py-3">
        <div class="text-xs text-zinc-400">p50</div>
        <div class="font-mono-num mt-1 truncate text-lg font-semibold text-zinc-50 sm:text-xl">
          {httpHasSamples && httpSummary ? formatLatencyMs(httpSummary.p50_ms) : '—'}
        </div>
      </div>

      <div class="min-w-0 rounded-xl border border-white/6 bg-zinc-950/55 px-3.5 py-3">
        <div class="text-xs text-zinc-400">p95</div>
        <div class="font-mono-num mt-1 truncate text-lg font-semibold text-zinc-50 sm:text-xl">
          {httpHasSamples && httpSummary ? formatLatencyMs(httpSummary.p95_ms) : '—'}
        </div>
      </div>

      <div class="min-w-0 rounded-xl border border-white/6 bg-zinc-950/55 px-3.5 py-3">
        <div class="text-xs text-zinc-400">p99</div>
        <div class="font-mono-num mt-1 truncate text-lg font-semibold text-zinc-50 sm:text-xl">
          {httpHasSamples && httpSummary ? formatLatencyMs(httpSummary.p99_ms) : '—'}
        </div>
      </div>

      <div class="min-w-0 rounded-xl border border-white/6 bg-zinc-950/55 px-3.5 py-3">
        <div class="text-xs text-zinc-400">API 請求數</div>
        <div class="font-mono-num mt-1 truncate text-lg font-semibold text-zinc-50 sm:text-xl">
          {httpSummary ? httpSummary.requests.toLocaleString('en-US') : '—'}
        </div>
      </div>

      <div class="col-span-2 min-w-0 rounded-xl border border-white/6 bg-zinc-950/55 px-3.5 py-3 sm:col-span-2 lg:col-span-1">
        <div class="text-xs text-zinc-400">錯誤（4xx / 5xx）</div>
        {#if httpSummary}
          <div class="font-mono-num mt-1 flex items-baseline gap-1.5 text-lg font-semibold sm:text-xl">
            <span class={httpSummary.errors_4xx > 0 ? 'text-amber-300' : 'text-zinc-300'}>
              {httpSummary.errors_4xx.toLocaleString('en-US')}
            </span>
            <span class="text-sm font-normal text-zinc-600">/</span>
            <span class={httpSummary.errors_5xx > 0 ? 'text-rose-300' : 'text-zinc-300'}>
              {httpSummary.errors_5xx.toLocaleString('en-US')}
            </span>
          </div>
        {:else}
          <div class="font-mono-num mt-1 text-lg font-semibold text-zinc-50 sm:text-xl">—</div>
        {/if}
      </div>
    </div>

    <div class="font-mono-num mt-3 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-zinc-400">
      <span>
        平均 <span class="text-zinc-200">{httpHasSamples && httpSummary ? formatLatencyMs(httpSummary.avg_ms) : '—'}</span>
      </span>
      <span class="text-zinc-600">·</span>
      <span>
        最大 <span class="text-zinc-200">{httpHasSamples && httpSummary ? formatLatencyMs(httpSummary.max_ms) : '—'}</span>
      </span>
    </div>
  </Card>
  {/if}

  <!-- Active Streams & Relay Status Matrix -->
  <Card padding="p-0" class="overflow-hidden">
    <div class="flex flex-wrap items-center justify-between gap-3 border-b border-white/8 px-5 py-4 sm:px-6">
      <div>
        <h2 class="text-base font-semibold tracking-tight text-zinc-50">活躍串流與轉推矩陣</h2>
        <p class="mt-0.5 text-xs text-zinc-400">點擊任一串流列可進入詳細控制與即時預覽</p>
      </div>
      <div class="flex flex-wrap items-center gap-3 text-[11px] text-zinc-400">
        <span class="flex items-center gap-1.5">
          <span class="h-2 w-2 rounded-full bg-emerald-400" aria-hidden="true"></span>
          已連線
        </span>
        <span class="flex items-center gap-1.5">
          <span class="h-2 w-2 rounded-full bg-amber-400" aria-hidden="true"></span>
          連線/重連中
        </span>
        <span class="flex items-center gap-1.5">
          <span class="h-2 w-2 rounded-full bg-rose-400" aria-hidden="true"></span>
          錯誤
        </span>
        <span class="flex items-center gap-1.5">
          <span class="h-2 w-2 rounded-full bg-sky-400" aria-hidden="true"></span>
          等待串流碼
        </span>
        <span class="flex items-center gap-1.5">
          <span class="h-2 w-2 rounded-full bg-zinc-500" aria-hidden="true"></span>
          停用/待機
        </span>
      </div>
    </div>

    {#if streamsStore.loading && !streamsStore.loaded}
      <div class="space-y-3 p-5 sm:p-6">
        {#each [1, 2] as n (n)}
          <div class="h-16 animate-pulse rounded-xl bg-zinc-900/80"></div>
        {/each}
      </div>
    {:else if activeStreams.length === 0}
      <div class="flex flex-col items-center justify-center px-6 py-14 text-center">
        <div
          class="mb-3.5 flex h-12 w-12 items-center justify-center rounded-2xl border border-white/10 bg-zinc-900/90 text-zinc-400"
        >
          <Icon name="streams" size={22} />
        </div>
        <h3 class="text-sm font-semibold text-zinc-100">目前沒有直播中的串流</h3>
        <p class="mt-1.5 max-w-md text-xs leading-relaxed text-zinc-400">
          請前往「轉推目標」頁面設定推流金鑰與 OBS 伺服器位址，開始推流後此處將即時顯示串流與轉推平台狀態。
        </p>
        <button
          type="button"
          onclick={() => router.navigate('/stream-keys')}
          class="mt-5 inline-flex min-h-[40px] cursor-pointer items-center gap-2 rounded-xl border border-emerald-500/30 bg-emerald-500/12 px-4 text-xs font-medium text-emerald-200 transition-colors hover:bg-emerald-500/20 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
        >
          <Icon name="keys" size={15} />
          <span>前往轉推目標</span>
        </button>
      </div>
    {:else}
      <!-- Desktop table -->
      <div class="hidden overflow-x-auto md:block">
        <table class="w-full min-w-[780px] text-left text-sm">
          <thead>
            <tr class="border-b border-white/8 bg-zinc-950/40 text-xs font-medium text-zinc-400">
              <th class="px-5 py-3 sm:px-6">串流</th>
              <th class="px-4 py-3">編碼與規格</th>
              <th class="px-4 py-3 text-right">碼率</th>
              <th class="px-4 py-3 text-right">FPS</th>
              <th class="px-4 py-3 text-right">觀看</th>
              <th class="px-4 py-3 text-right">持續時間</th>
              <th class="px-5 py-3 sm:px-6">轉推目標狀態</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-white/6">
            {#each activeStreams as stream (stream.id)}
              {const uptime = $derived(computeUptimeSeconds(stream.started_at, nowMs, stream.uptime_seconds))}
              <tr
                class="group cursor-pointer transition-colors hover:bg-white/4 focus-visible:bg-white/6 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-emerald-400/60"
                onclick={() => router.navigate('/streams')}
                tabindex="0"
                onkeydown={(e) => {
                  if (e.key === 'Enter' || e.key === ' ') {
                    e.preventDefault();
                    router.navigate('/streams');
                  }
                }}
              >
                <td class="px-5 py-4 sm:px-6">
                  <div class="flex items-start gap-2.5">
                    <span class="relative mt-1.5 inline-flex h-2.5 w-2.5 shrink-0 items-center justify-center" aria-hidden="true">
                      <span class="animate-live-ping absolute inline-flex h-full w-full rounded-full bg-emerald-400"></span>
                      <span class="relative inline-flex h-2 w-2 rounded-full bg-emerald-400"></span>
                    </span>
                    <div class="min-w-0">
                      <div class="flex items-center gap-2">
                        <span class="max-w-[240px] truncate font-medium text-zinc-100 group-hover:text-white">
                          {stream.title || maskSecret(stream.stream_key)}
                        </span>
                        <span class="rounded bg-emerald-500/12 px-1.5 py-0.5 text-[10px] font-semibold text-emerald-300">
                          LIVE
                        </span>
                      </div>
                      <div class="font-mono-num mt-0.5 flex flex-wrap items-center gap-x-2 text-xs text-zinc-400">
                        <span class="max-w-[260px] truncate">{stream.app}/{maskSecret(stream.stream_key)}</span>
                        {#if authStore.isAdmin}
                          <span class="font-sans text-zinc-500">({stream.username})</span>
                        {/if}
                      </div>
                    </div>
                  </div>
                </td>

                <td class="px-4 py-4">
                  <div class="flex flex-wrap items-center gap-1.5">
                    {#if stream.video_codec}
                      <span class="font-mono-num rounded border border-white/10 bg-zinc-800/80 px-1.5 py-0.5 text-[11px] text-zinc-200">
                        {stream.video_codec}
                      </span>
                    {/if}
                    {#if stream.audio_codec}
                      <span class="font-mono-num rounded border border-white/10 bg-zinc-800/80 px-1.5 py-0.5 text-[11px] text-zinc-200">
                        {stream.audio_codec}
                      </span>
                    {/if}
                    {#if stream.width > 0 && stream.height > 0}
                      <span class="font-mono-num text-xs text-zinc-400">
                        {stream.width}×{stream.height}
                      </span>
                    {:else if !stream.video_codec && !stream.audio_codec}
                      <span class="text-xs text-zinc-400">偵測中</span>
                    {/if}
                  </div>
                </td>

                <td class="font-mono-num px-4 py-4 text-right text-sky-300 whitespace-nowrap">
                  {formatBitrate(stream.bitrate_kbps)}
                </td>

                <td class="font-mono-num px-4 py-4 text-right text-zinc-200 whitespace-nowrap">
                  {stream.fps > 0 ? stream.fps.toFixed(1) : '—'}
                </td>

                <td class="font-mono-num px-4 py-4 text-right text-zinc-200 whitespace-nowrap">
                  {stream.viewers}
                </td>

                <td class="font-mono-num px-4 py-4 text-right text-zinc-300 whitespace-nowrap">
                  {formatUptimeClock(uptime)}
                </td>

                <td class="px-5 py-4 sm:px-6">
                  {#if stream.relays.length === 0}
                    <span class="text-xs text-zinc-400">未設定轉推</span>
                  {:else}
                    <div class="flex flex-wrap items-center gap-1.5">
                      {#each stream.relays as relay (relay.id)}
                        {const rmeta = $derived(RELAY_STATE_META[relay.state] ?? RELAY_STATE_META.offline)}
                        <span
                          title={`${relay.name}（${rmeta.label}）${relay.last_error ? ` — ${relay.last_error}` : ''}`}
                          class={`inline-flex items-center gap-1.5 rounded-lg border py-1 pr-2 pl-1 text-[11px] ${
                            relay.state === 'awaiting_secret'
                              ? 'border-sky-500/30 bg-sky-500/10'
                              : 'border-white/8 bg-zinc-900/90'
                          }`}
                        >
                          <PlatformBadge platform={relay.platform} compact />
                          <span class={`h-1.5 w-1.5 shrink-0 rounded-full ${rmeta.dotClass}`} aria-hidden="true"></span>
                          <span class={`max-w-[90px] truncate ${relay.state === 'awaiting_secret' ? 'text-sky-200' : 'text-zinc-300'}`}>{rmeta.label}</span>
                        </span>
                      {/each}
                    </div>
                  {/if}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>

      <!-- Mobile cards -->
      <div class="divide-y divide-white/8 md:hidden">
        {#each activeStreams as stream (stream.id)}
          {const uptime = $derived(computeUptimeSeconds(stream.started_at, nowMs, stream.uptime_seconds))}
          <button
            type="button"
            onclick={() => router.navigate('/streams')}
            class="block w-full cursor-pointer space-y-3 p-4 text-left transition-colors hover:bg-white/4 focus-visible:bg-white/6 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-emerald-400/60"
          >
            <div class="flex items-start justify-between gap-2">
              <div class="flex min-w-0 items-start gap-2.5">
                <span class="relative mt-1.5 inline-flex h-2.5 w-2.5 shrink-0 items-center justify-center" aria-hidden="true">
                  <span class="animate-live-ping absolute inline-flex h-full w-full rounded-full bg-emerald-400"></span>
                  <span class="relative inline-flex h-2 w-2 rounded-full bg-emerald-400"></span>
                </span>
                <div class="min-w-0">
                  <div class="flex flex-wrap items-center gap-1.5">
                    <span class="truncate font-semibold text-zinc-100">
                      {stream.title || maskSecret(stream.stream_key)}
                    </span>
                    <span class="rounded bg-emerald-500/12 px-1.5 py-0.5 text-[10px] font-semibold text-emerald-300">
                      LIVE
                    </span>
                  </div>
                  <div class="font-mono-num mt-0.5 break-all text-xs text-zinc-400">
                    {stream.app}/{maskSecret(stream.stream_key)}
                    {#if authStore.isAdmin}
                      <span class="font-sans text-zinc-500"> ({stream.username})</span>
                    {/if}
                  </div>
                </div>
              </div>
              <Icon name="chevron-right" size={16} class="mt-0.5 shrink-0 text-zinc-500" />
            </div>

            <div class="grid grid-cols-4 gap-1.5 rounded-xl border border-white/6 bg-zinc-950/55 px-2.5 py-2 text-[11px]">
              <div class="min-w-0">
                <div class="text-zinc-400">碼率</div>
                <div class="font-mono-num mt-0.5 truncate font-medium text-sky-300">
                  {formatBitrate(stream.bitrate_kbps)}
                </div>
              </div>
              <div class="min-w-0">
                <div class="text-zinc-400">FPS</div>
                <div class="font-mono-num mt-0.5 font-medium text-zinc-200">
                  {stream.fps > 0 ? stream.fps.toFixed(1) : '—'}
                </div>
              </div>
              <div class="min-w-0">
                <div class="text-zinc-400">觀看</div>
                <div class="font-mono-num mt-0.5 font-medium text-zinc-200">
                  {stream.viewers}
                </div>
              </div>
              <div class="min-w-0">
                <div class="text-zinc-400">時長</div>
                <div class="font-mono-num mt-0.5 truncate font-medium text-zinc-300">
                  {formatUptimeClock(uptime)}
                </div>
              </div>
            </div>

            <div class="flex flex-wrap items-center gap-1.5">
              {#if stream.video_codec}
                <span class="font-mono-num rounded border border-white/10 bg-zinc-800/80 px-1.5 py-0.5 text-[10px] text-zinc-300">
                  {stream.video_codec}
                </span>
              {/if}
              {#if stream.audio_codec}
                <span class="font-mono-num rounded border border-white/10 bg-zinc-800/80 px-1.5 py-0.5 text-[10px] text-zinc-300">
                  {stream.audio_codec}
                </span>
              {/if}
              {#if stream.width > 0 && stream.height > 0}
                <span class="font-mono-num text-[11px] text-zinc-400">
                  {stream.width}×{stream.height}
                </span>
              {/if}
            </div>

            {#if stream.relays.length === 0}
              <div class="text-xs text-zinc-400">未設定轉推目標</div>
            {:else}
              <div class="flex flex-wrap items-center gap-1.5">
                {#each stream.relays as relay (relay.id)}
                  {const rmeta = $derived(RELAY_STATE_META[relay.state] ?? RELAY_STATE_META.offline)}
                  <span
                    class={`inline-flex items-center gap-1.5 rounded-lg border py-1 pr-2 pl-1 text-[11px] ${
                      relay.state === 'awaiting_secret'
                        ? 'border-sky-500/30 bg-sky-500/10'
                        : 'border-white/8 bg-zinc-900/90'
                    }`}
                  >
                    <PlatformBadge platform={relay.platform} compact />
                    <span class={`h-1.5 w-1.5 shrink-0 rounded-full ${rmeta.dotClass}`} aria-hidden="true"></span>
                    <span class={relay.state === 'awaiting_secret' ? 'text-sky-200' : 'text-zinc-300'}>{rmeta.label}</span>
                  </span>
                {/each}
              </div>
            {/if}
          </button>
        {/each}
      </div>
    {/if}
  </Card>
</div>
