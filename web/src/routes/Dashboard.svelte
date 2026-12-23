<script lang="ts">
  import { onMount } from 'svelte';
  import BandwidthChart from '../lib/components/BandwidthChart.svelte';
  import Card from '../lib/components/Card.svelte';
  import Icon from '../lib/components/Icon.svelte';
  import PlatformBadge from '../lib/components/PlatformBadge.svelte';
  import {
    computeGraceRemainingSeconds,
    computeUptimeSeconds,
    formatBitrate,
    formatLatencyMs,
    formatMbps,
    formatShortTime,
    formatUptimeClock,
    maskSecret
  } from '../lib/format';
  import { t, tPlural } from '../lib/i18n/index.svelte';
  import { authStore } from '../lib/stores/auth.svelte';
  import { router } from '../lib/stores/router.svelte';
  import { statsStore } from '../lib/stores/stats.svelte';
  import { streamsStore } from '../lib/stores/streams.svelte';
  import { getRelayErrorClassBadge, getRelayStateMeta, type Recording } from '../lib/types';

  let nowMs = $state(statsStore.serverNowMs);

  onMount(() => {
    streamsStore.fetch();
    const timer = setInterval(() => {
      nowMs = statsStore.serverNowMs;
    }, 1000);
    return () => clearInterval(timer);
  });

  $effect(() => {
    nowMs = statsStore.serverNowMs;
  });

  const activeStreams = $derived(streamsStore.items);
  const reconnectingStreamCount = $derived(
    activeStreams.filter((s) => s.state === 'reconnecting').length
  );
  const inboundMbpsText = $derived(formatMbps(statsStore.inboundBps));
  const outboundMbpsText = $derived(formatMbps(statsStore.outboundBps));
  const inboundKbps = $derived(Math.round(statsStore.inboundBps / 1000));
  const outboundKbps = $derived(Math.round(statsStore.outboundBps / 1000));
  const httpSummary = $derived(statsStore.http);
  const httpHasSamples = $derived(httpSummary !== null && httpSummary.requests > 0);
  const httpWindowLabel = $derived.by(() => {
    const secs = httpSummary?.window_seconds ?? 300;
    if (secs >= 60 && secs % 60 === 0) {
      const mins = secs / 60;
      return tPlural(mins, 'common.minuteUnit_one', 'common.minuteUnit_other');
    }
    return tPlural(secs, 'common.secondUnit_one', 'common.secondUnit_other');
  });
</script>

{#snippet recordingBadge(recording: Recording)}
  {#if recording.state === 'recording'}
    <span
      title={recording.filename
        ? t('streams.recordingTooltip', { filename: recording.filename })
        : t('streams.recordingBadge')}
      class="inline-flex shrink-0 items-center gap-1 rounded-full border border-rose-500/30 bg-rose-500/10 px-2 py-0.5 text-[10px] font-semibold whitespace-nowrap text-rose-300"
    >
      <span class="h-1.5 w-1.5 rounded-full bg-rose-400" aria-hidden="true"></span>
      <span>{t('streams.recordingBadge')}</span>
    </span>
  {:else if recording.state === 'limit_reached'}
    <span
      title={t('streams.recordingLimitTooltip')}
      class="inline-flex shrink-0 items-center gap-1 rounded-full border border-amber-500/35 bg-amber-500/12 px-2 py-0.5 text-[10px] font-semibold whitespace-nowrap text-amber-300"
    >
      <span class="h-1.5 w-1.5 rounded-full bg-amber-400" aria-hidden="true"></span>
      <span>{t('streams.recordingLimitBadge')}</span>
    </span>
  {:else if recording.state === 'error'}
    <span
      title={t('streams.recordingErrorTooltip')}
      class="inline-flex shrink-0 items-center gap-1 rounded-full border border-rose-500/45 bg-rose-500/15 px-2 py-0.5 text-[10px] font-semibold whitespace-nowrap text-rose-200"
    >
      <span class="h-1.5 w-1.5 rounded-full bg-rose-400" aria-hidden="true"></span>
      <span>{t('streams.recordingErrorBadge')}</span>
    </span>
  {/if}
{/snippet}

<div class="space-y-6">
  <!-- Header -->
  <div class="flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between">
    <div>
      <h1 class="text-2xl font-semibold tracking-tight text-zinc-50">{t('dashboard.title')}</h1>
      <p class="mt-1 text-sm text-zinc-400">{t('dashboard.subtitle')}</p>
    </div>

    <div class="flex items-center justify-between gap-2.5 text-xs text-zinc-400 sm:justify-end">
      {#if statsStore.lastMessageAt}
        <span class="font-mono-num">
          {t('dashboard.lastUpdated', { time: formatShortTime(statsStore.lastMessageAt) })}
        </span>
      {/if}
      <button
        type="button"
        onclick={() => streamsStore.fetch()}
        disabled={streamsStore.loading}
        class="inline-flex min-h-[38px] shrink-0 cursor-pointer items-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900/80 px-3.5 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50 max-sm:min-h-[40px]"
      >
        <Icon name={streamsStore.loading ? 'spinner' : 'refresh'} size={14} />
        <span>{t('common.refresh')}</span>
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
        <span>{t('common.retry')}</span>
      </button>
    </div>
  {/if}

  <!-- KPI Grid -->
  <section aria-label={t('dashboard.kpiAria')} class="grid grid-cols-2 gap-3 sm:gap-4 xl:grid-cols-4">
    <!-- Active Streams -->
    <Card padding="p-3.5 sm:p-5">
      <div class="flex items-center justify-between gap-2">
        <span class="truncate text-xs font-medium text-zinc-300 sm:text-sm">{t('dashboard.kpiActiveStreams')}</span>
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
      <div class="mt-1.5 flex flex-wrap items-center gap-x-2 text-[11px] text-zinc-400 sm:mt-2 sm:text-xs">
        <span class="font-mono-num truncate">{t('dashboard.kpiViewers', { count: statsStore.totalViewers })}</span>
        {#if reconnectingStreamCount > 0}
          <span class="font-mono-num whitespace-nowrap text-amber-300">
            {t('dashboard.kpiReconnecting', { count: reconnectingStreamCount })}
          </span>
        {/if}
      </div>
    </Card>

    <!-- Active Relays -->
    <Card padding="p-3.5 sm:p-5">
      <div class="flex items-center justify-between gap-2">
        <span class="truncate text-xs font-medium text-zinc-300 sm:text-sm">{t('dashboard.kpiActiveRelays')}</span>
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
        <span class="font-mono-num">{t('dashboard.kpiConfigured', { count: statsStore.configuredRelayCount })}</span>
        {#if statsStore.errorRelayCount > 0}
          <span class="font-mono-num text-rose-300">{t('dashboard.kpiAbnormal', { count: statsStore.errorRelayCount })}</span>
        {/if}
      </div>
    </Card>

    <!-- Inbound Bandwidth -->
    <Card padding="p-3.5 sm:p-5">
      <div class="flex items-center justify-between gap-2">
        <span class="flex min-w-0 items-center gap-1.5 text-xs font-medium text-zinc-300 sm:gap-2 sm:text-sm">
          <span class="h-2 w-2 shrink-0 rounded-full bg-sky-400" aria-hidden="true"></span>
          <span class="truncate">{t('dashboard.kpiInbound')}</span>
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
        <span class="max-sm:hidden"> {t('dashboard.kpiSourceTotal')}</span>
      </div>
    </Card>

    <!-- Outbound Bandwidth -->
    <Card padding="p-3.5 sm:p-5">
      <div class="flex items-center justify-between gap-2">
        <span class="flex min-w-0 items-center gap-1.5 text-xs font-medium text-zinc-300 sm:gap-2 sm:text-sm">
          <span class="h-2 w-2 shrink-0 rounded-full bg-purple-400" aria-hidden="true"></span>
          <span class="truncate">{t('dashboard.kpiOutbound')}</span>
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
          {t('dashboard.kpiDropped')}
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
        <h2 class="text-base font-semibold tracking-tight text-zinc-50">{t('dashboard.chartTitle')}</h2>
        <p class="mt-0.5 text-xs text-zinc-400">{t('dashboard.chartSubtitle')}</p>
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
        <h2 class="text-base font-semibold tracking-tight text-zinc-50">{t('dashboard.httpTitle')}</h2>
        <p class="mt-0.5 text-xs text-zinc-400">{t('dashboard.httpSubtitle', { window: httpWindowLabel })}</p>
      </div>
      {#if authStore.isAdmin}
        <button
          type="button"
          onclick={() => router.navigate('/access-log')}
          class="inline-flex min-h-[34px] shrink-0 cursor-pointer items-center gap-1 rounded-xl border border-white/10 bg-zinc-900/80 px-3 text-xs font-medium text-zinc-200 transition-colors hover:border-emerald-500/35 hover:bg-emerald-500/10 hover:text-emerald-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
        >
          <span>{t('dashboard.viewAccessLog')}</span>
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
        <div class="text-xs text-zinc-400">{t('dashboard.httpRequests')}</div>
        <div class="font-mono-num mt-1 truncate text-lg font-semibold text-zinc-50 sm:text-xl">
          {httpSummary ? httpSummary.requests.toLocaleString('en-US') : '—'}
        </div>
      </div>

      <div class="col-span-2 min-w-0 rounded-xl border border-white/6 bg-zinc-950/55 px-3.5 py-3 sm:col-span-2 lg:col-span-1">
        <div class="text-xs text-zinc-400">{t('dashboard.httpErrors')}</div>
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
        {t('dashboard.httpAvg')} <span class="text-zinc-200">{httpHasSamples && httpSummary ? formatLatencyMs(httpSummary.avg_ms) : '—'}</span>
      </span>
      <span class="text-zinc-600">·</span>
      <span>
        {t('dashboard.httpMax')} <span class="text-zinc-200">{httpHasSamples && httpSummary ? formatLatencyMs(httpSummary.max_ms) : '—'}</span>
      </span>
    </div>
  </Card>
  {/if}

  <!-- Active Streams & Relay Status Matrix -->
  <Card padding="p-0" class="overflow-hidden">
    <div class="flex flex-wrap items-center justify-between gap-3 border-b border-white/8 px-5 py-4 sm:px-6">
      <div>
        <h2 class="text-base font-semibold tracking-tight text-zinc-50">{t('dashboard.matrixTitle')}</h2>
        <p class="mt-0.5 text-xs text-zinc-400">{t('dashboard.matrixSubtitle')}</p>
      </div>
      <div class="flex flex-wrap items-center gap-3 text-[11px] text-zinc-400">
        <span class="flex items-center gap-1.5">
          <span class="h-2 w-2 rounded-full bg-emerald-400" aria-hidden="true"></span>
          {t('dashboard.legendConnected')}
        </span>
        <span class="flex items-center gap-1.5">
          <span class="h-2 w-2 rounded-full bg-amber-400" aria-hidden="true"></span>
          {t('dashboard.legendConnecting')}
        </span>
        <span class="flex items-center gap-1.5">
          <span class="h-2 w-2 rounded-full bg-rose-400" aria-hidden="true"></span>
          {t('dashboard.legendError')}
        </span>
        <span class="flex items-center gap-1.5">
          <span class="h-2 w-2 rounded-full bg-sky-400" aria-hidden="true"></span>
          {t('dashboard.legendAwaiting')}
        </span>
        <span class="flex items-center gap-1.5">
          <span class="h-2 w-2 rounded-full bg-zinc-500" aria-hidden="true"></span>
          {t('dashboard.legendInactive')}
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
        <h3 class="text-sm font-semibold text-zinc-100">{t('dashboard.emptyTitle')}</h3>
        <p class="mt-1.5 max-w-md text-xs leading-relaxed text-zinc-400">
          {t('dashboard.emptyDesc')}
        </p>
        <button
          type="button"
          onclick={() => router.navigate('/stream-keys')}
          class="mt-5 inline-flex min-h-[40px] cursor-pointer items-center gap-2 rounded-xl border border-emerald-500/30 bg-emerald-500/12 px-4 text-xs font-medium text-emerald-200 transition-colors hover:bg-emerald-500/20 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
        >
          <Icon name="keys" size={15} />
          <span>{t('dashboard.goToTargets')}</span>
        </button>
      </div>
    {:else}
      <!-- Desktop table -->
      <div class="hidden overflow-x-auto md:block">
        <table class="w-full min-w-[780px] text-left text-sm">
          <thead>
            <tr class="border-b border-white/8 bg-zinc-950/40 text-xs font-medium text-zinc-400">
              <th class="px-5 py-3 sm:px-6">{t('dashboard.colStream')}</th>
              <th class="px-4 py-3">{t('dashboard.colCodec')}</th>
              <th class="px-4 py-3 text-right">{t('dashboard.colBitrate')}</th>
              <th class="px-4 py-3 text-right">{t('dashboard.colFps')}</th>
              <th class="px-4 py-3 text-right">{t('dashboard.colViewers')}</th>
              <th class="px-4 py-3 text-right">{t('dashboard.colDuration')}</th>
              <th class="px-5 py-3 sm:px-6">{t('dashboard.colRelays')}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-white/6">
            {#each activeStreams as stream (stream.id)}
              {const uptime = $derived(computeUptimeSeconds(stream.started_at, nowMs, stream.uptime_seconds))}
              {const isStreamReconnecting = $derived(stream.state === 'reconnecting')}
              {const graceRemaining = $derived(
                isStreamReconnecting ? computeGraceRemainingSeconds(stream.grace_until, nowMs) : null
              )}
              <tr
                class={`group cursor-pointer transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-emerald-400/60 ${
                  isStreamReconnecting
                    ? 'bg-amber-500/4 hover:bg-amber-500/8 focus-visible:bg-amber-500/8'
                    : 'hover:bg-white/4 focus-visible:bg-white/6'
                }`}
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
                      <span
                        class={`animate-live-ping absolute inline-flex h-full w-full rounded-full ${
                          isStreamReconnecting ? 'bg-amber-400' : 'bg-emerald-400'
                        }`}
                      ></span>
                      <span
                        class={`relative inline-flex h-2 w-2 rounded-full ${
                          isStreamReconnecting ? 'bg-amber-400' : 'bg-emerald-400'
                        }`}
                      ></span>
                    </span>
                    <div class="min-w-0">
                      <div class="flex items-center gap-2">
                        <span class="max-w-[240px] truncate font-medium text-zinc-100 group-hover:text-white">
                          {stream.title || maskSecret(stream.stream_key)}
                        </span>
                        {#if isStreamReconnecting}
                          <span class="tabular-nums shrink-0 rounded border border-amber-500/30 bg-amber-500/12 px-1.5 py-0.5 text-[10px] font-semibold whitespace-nowrap text-amber-300">
                            {graceRemaining !== null
                              ? t('streams.stateReconnectingCountdown', { seconds: graceRemaining })
                              : t('streams.stateReconnecting')}
                          </span>
                        {:else}
                          <span class="rounded bg-emerald-500/12 px-1.5 py-0.5 text-[10px] font-semibold text-emerald-300">
                            LIVE
                          </span>
                        {/if}
                        {#if stream.recording}
                          {@render recordingBadge(stream.recording)}
                        {/if}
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
                      <span class="text-xs text-zinc-400">{t('dashboard.detecting')}</span>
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
                    <span class="text-xs text-zinc-400">{t('dashboard.noRelays')}</span>
                  {:else}
                    <div class="flex flex-wrap items-center gap-1.5">
                      {#each stream.relays as relay (relay.id)}
                        {const rmeta = $derived(getRelayStateMeta(relay.state))}
                        {const errorClassBadge = $derived(getRelayErrorClassBadge(relay))}
                        {const tooltipSuffix = $derived.by(() => {
                          const parts: string[] = [];
                          if (relay.state === 'error') {
                            parts.push(t('relay.autoReconnectStopped'));
                          }
                          if (errorClassBadge) {
                            parts.push(errorClassBadge.label);
                          }
                          if (relay.last_error) {
                            parts.push(relay.last_error);
                          }
                          return parts.length > 0 ? ` — ${parts.join(' · ')}` : '';
                        })}
                        <span
                          title={t('dashboard.relayTooltip', {
                            name: relay.name,
                            state: rmeta.label,
                            error: tooltipSuffix
                          })}
                          class={`inline-flex max-w-full flex-wrap items-center gap-1.5 rounded-lg border py-1 pr-2 pl-1 text-[11px] ${
                            relay.state === 'awaiting_secret'
                              ? 'border-sky-500/30 bg-sky-500/10'
                              : relay.state === 'standby'
                                ? 'border-violet-500/30 bg-violet-500/10'
                                : relay.state === 'error'
                                  ? 'border-rose-500/35 bg-rose-500/10'
                                  : relay.state === 'reconnecting'
                                    ? 'border-amber-500/30 bg-amber-500/10'
                                    : 'border-white/8 bg-zinc-900/90'
                          }`}
                        >
                          <PlatformBadge platform={relay.platform} compact />
                          <span class={`h-1.5 w-1.5 shrink-0 rounded-full ${rmeta.dotClass}`} aria-hidden="true"></span>
                          <span
                            class={`max-w-[90px] truncate ${
                              relay.state === 'awaiting_secret'
                                ? 'text-sky-200'
                                : relay.state === 'standby'
                                  ? 'text-violet-200'
                                  : relay.state === 'error'
                                    ? 'text-rose-200'
                                    : relay.state === 'reconnecting'
                                      ? 'text-amber-200'
                                      : 'text-zinc-300'
                            }`}
                          >
                            {rmeta.label}
                          </span>
                          {#if relay.state === 'error' && errorClassBadge}
                            <span class="rounded border border-rose-400/30 bg-rose-500/20 px-1 py-0 text-[10px] font-medium whitespace-nowrap text-rose-100">
                              {errorClassBadge.label}
                            </span>
                          {/if}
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
          {const isStreamReconnecting = $derived(stream.state === 'reconnecting')}
          {const graceRemaining = $derived(
            isStreamReconnecting ? computeGraceRemainingSeconds(stream.grace_until, nowMs) : null
          )}
          <button
            type="button"
            onclick={() => router.navigate('/streams')}
            class={`block w-full cursor-pointer space-y-3 p-4 text-left transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-emerald-400/60 ${
              isStreamReconnecting
                ? 'bg-amber-500/4 hover:bg-amber-500/8 focus-visible:bg-amber-500/8'
                : 'hover:bg-white/4 focus-visible:bg-white/6'
            }`}
          >
            <div class="flex items-start justify-between gap-2">
              <div class="flex min-w-0 items-start gap-2.5">
                <span class="relative mt-1.5 inline-flex h-2.5 w-2.5 shrink-0 items-center justify-center" aria-hidden="true">
                  <span
                    class={`animate-live-ping absolute inline-flex h-full w-full rounded-full ${
                      isStreamReconnecting ? 'bg-amber-400' : 'bg-emerald-400'
                    }`}
                  ></span>
                  <span
                    class={`relative inline-flex h-2 w-2 rounded-full ${
                      isStreamReconnecting ? 'bg-amber-400' : 'bg-emerald-400'
                    }`}
                  ></span>
                </span>
                <div class="min-w-0">
                  <div class="flex flex-wrap items-center gap-1.5">
                    <span class="truncate font-semibold text-zinc-100">
                      {stream.title || maskSecret(stream.stream_key)}
                    </span>
                    {#if isStreamReconnecting}
                      <span class="tabular-nums shrink-0 rounded border border-amber-500/30 bg-amber-500/12 px-1.5 py-0.5 text-[10px] font-semibold whitespace-nowrap text-amber-300">
                        {graceRemaining !== null
                          ? t('streams.stateReconnectingCountdown', { seconds: graceRemaining })
                          : t('streams.stateReconnecting')}
                      </span>
                    {:else}
                      <span class="rounded bg-emerald-500/12 px-1.5 py-0.5 text-[10px] font-semibold text-emerald-300">
                        LIVE
                      </span>
                    {/if}
                    {#if stream.recording}
                      {@render recordingBadge(stream.recording)}
                    {/if}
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
                <div class="text-zinc-400">{t('dashboard.colBitrate')}</div>
                <div class="font-mono-num mt-0.5 truncate font-medium text-sky-300">
                  {formatBitrate(stream.bitrate_kbps)}
                </div>
              </div>
              <div class="min-w-0">
                <div class="text-zinc-400">{t('dashboard.colFps')}</div>
                <div class="font-mono-num mt-0.5 font-medium text-zinc-200">
                  {stream.fps > 0 ? stream.fps.toFixed(1) : '—'}
                </div>
              </div>
              <div class="min-w-0">
                <div class="text-zinc-400">{t('dashboard.colViewers')}</div>
                <div class="font-mono-num mt-0.5 font-medium text-zinc-200">
                  {stream.viewers}
                </div>
              </div>
              <div class="min-w-0">
                <div class="text-zinc-400">{t('dashboard.colDurationShort')}</div>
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
              <div class="text-xs text-zinc-400">{t('dashboard.noRelaysTarget')}</div>
            {:else}
              <div class="flex flex-wrap items-center gap-1.5">
                {#each stream.relays as relay (relay.id)}
                  {const rmeta = $derived(getRelayStateMeta(relay.state))}
                  {const errorClassBadge = $derived(getRelayErrorClassBadge(relay))}
                  <span
                    class={`inline-flex max-w-full flex-wrap items-center gap-1.5 rounded-lg border py-1 pr-2 pl-1 text-[11px] ${
                      relay.state === 'awaiting_secret'
                        ? 'border-sky-500/30 bg-sky-500/10'
                        : relay.state === 'standby'
                          ? 'border-violet-500/30 bg-violet-500/10'
                          : relay.state === 'error'
                            ? 'border-rose-500/35 bg-rose-500/10'
                            : relay.state === 'reconnecting'
                              ? 'border-amber-500/30 bg-amber-500/10'
                              : 'border-white/8 bg-zinc-900/90'
                    }`}
                  >
                    <PlatformBadge platform={relay.platform} compact />
                    <span class={`h-1.5 w-1.5 shrink-0 rounded-full ${rmeta.dotClass}`} aria-hidden="true"></span>
                    <span
                      class={
                        relay.state === 'awaiting_secret'
                          ? 'text-sky-200'
                          : relay.state === 'standby'
                            ? 'text-violet-200'
                            : relay.state === 'error'
                              ? 'text-rose-200'
                              : relay.state === 'reconnecting'
                                ? 'text-amber-200'
                                : 'text-zinc-300'
                      }
                    >
                      {rmeta.label}
                    </span>
                    {#if relay.state === 'error' && errorClassBadge}
                      <span class="rounded border border-rose-400/30 bg-rose-500/20 px-1 py-0 text-[10px] font-medium whitespace-nowrap text-rose-100">
                        {errorClassBadge.label}
                      </span>
                    {:else if relay.state === 'reconnecting' && errorClassBadge}
                      <span class="rounded border border-amber-400/30 bg-amber-500/15 px-1 py-0 text-[10px] font-medium whitespace-nowrap text-amber-200">
                        {errorClassBadge.label}
                      </span>
                    {/if}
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
