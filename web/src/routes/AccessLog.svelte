<script lang="ts">
  import { onMount } from 'svelte';
  import { api, ApiError } from '../lib/api';
  import Card from '../lib/components/Card.svelte';
  import Icon from '../lib/components/Icon.svelte';
  import Toggle from '../lib/components/Toggle.svelte';
  import { formatBytes, formatDateTime, formatLatencyMs, formatShortTime } from '../lib/format';
  import { t, tPlural, type MessageKey } from '../lib/i18n/index.svelte';
  import type { AccessEntry, LatencySummary } from '../lib/types';

  type KindFilter = '' | 'api' | 'flv' | 'ws' | 'asset';

  const FETCH_LIMIT = 500;
  const POLL_INTERVAL_MS = 3000;

  const FILTER_OPTIONS: readonly { value: KindFilter; labelKey: MessageKey }[] = [
    { value: '', labelKey: 'accessLog.filterAll' },
    { value: 'api', labelKey: 'accessLog.filterApi' },
    { value: 'flv', labelKey: 'accessLog.filterFlv' },
    { value: 'ws', labelKey: 'accessLog.filterWs' },
    { value: 'asset', labelKey: 'accessLog.filterAsset' }
  ];

  let entries = $state<AccessEntry[]>([]);
  let summary = $state<LatencySummary | null>(null);
  let loading = $state(true);
  let loaded = $state(false);
  let error = $state<string | null>(null);
  let selectedKind = $state<KindFilter>('');
  let autoRefresh = $state(true);
  let lastUpdatedAt = $state<number | null>(null);

  let requestSeq = 0;
  let inFlight = false;
  let destroyed = false;

  const hasLatencySamples = $derived(summary !== null && summary.requests > 0);
  const windowLabel = $derived.by(() => {
    const secs = summary?.window_seconds ?? 300;
    if (secs >= 60 && secs % 60 === 0) {
      return tPlural(secs / 60, 'common.minuteUnit_one', 'common.minuteUnit_other');
    }
    return tPlural(secs, 'common.secondUnit_one', 'common.secondUnit_other');
  });
  const errors4xx = $derived(summary?.errors_4xx ?? 0);
  const errors5xx = $derived(summary?.errors_5xx ?? 0);
  const errorCardIconClass = $derived(
    errors5xx > 0
      ? 'border-rose-500/30 bg-rose-500/12 text-rose-300'
      : errors4xx > 0
        ? 'border-amber-500/30 bg-amber-500/12 text-amber-300'
        : 'border-white/10 bg-zinc-800/80 text-zinc-300'
  );

  async function loadLog(options: { silent?: boolean; kind?: KindFilter } = {}) {
    const { silent = false, kind = selectedKind } = options;
    if (silent && inFlight) return;

    const seq = ++requestSeq;
    inFlight = true;
    if (!silent) {
      loading = true;
    }

    try {
      const res = await api.getAccessLog({
        limit: FETCH_LIMIT,
        kind: kind || undefined
      });
      if (destroyed || seq !== requestSeq) return;
      entries = Array.isArray(res.entries) ? res.entries : [];
      if (res.summary && typeof res.summary === 'object') {
        summary = res.summary;
      }
      loaded = true;
      error = null;
      lastUpdatedAt = Date.now();
    } catch (err) {
      if (destroyed || seq !== requestSeq) return;
      if (err instanceof ApiError && err.status === 401) return;
      error = err instanceof Error ? err.message : t('accessLog.errLoad');
    } finally {
      if (!destroyed && seq === requestSeq) {
        inFlight = false;
        loading = false;
      }
    }
  }

  function selectKind(nextKind: KindFilter) {
    if (selectedKind === nextKind) return;
    selectedKind = nextKind;
    void loadLog({ kind: nextKind });
  }

  function handleToggleAutoRefresh(next: boolean) {
    autoRefresh = next;
    if (next && !document.hidden) {
      void loadLog({ silent: true });
    }
  }

  onMount(() => {
    void loadLog();

    const onVisibilityChange = () => {
      if (!document.hidden && autoRefresh) {
        void loadLog({ silent: true });
      }
    };
    document.addEventListener('visibilitychange', onVisibilityChange);

    return () => {
      destroyed = true;
      document.removeEventListener('visibilitychange', onVisibilityChange);
    };
  });

  $effect(() => {
    if (!autoRefresh) return;
    const timer = setInterval(() => {
      if (!document.hidden && !inFlight) {
        void loadLog({ silent: true });
      }
    }, POLL_INTERVAL_MS);
    return () => clearInterval(timer);
  });

  function formatEntryClock(iso: string): string {
    const parsed = Date.parse(iso);
    if (Number.isNaN(parsed)) return '—';
    return formatShortTime(parsed);
  }

  function fullRequestPath(entry: AccessEntry): string {
    return entry.query ? `${entry.path}?${entry.query}` : entry.path;
  }

  function methodBadgeClass(method: string): string {
    switch (method.toUpperCase()) {
      case 'GET':
      case 'HEAD':
        return 'border-sky-500/25 bg-sky-500/10 text-sky-300';
      case 'POST':
        return 'border-emerald-500/25 bg-emerald-500/10 text-emerald-300';
      case 'PUT':
      case 'PATCH':
        return 'border-amber-500/25 bg-amber-500/10 text-amber-300';
      case 'DELETE':
        return 'border-rose-500/25 bg-rose-500/10 text-rose-300';
      default:
        return 'border-white/10 bg-zinc-800/80 text-zinc-300';
    }
  }

  function kindMeta(kind: string): { label: string; badgeClass: string } {
    switch (kind) {
      case 'api':
        return {
          label: 'API',
          badgeClass: 'border-emerald-500/25 bg-emerald-500/10 text-emerald-300'
        };
      case 'flv':
        return {
          label: 'FLV',
          badgeClass: 'border-purple-500/25 bg-purple-500/10 text-purple-300'
        };
      case 'ws':
        return {
          label: 'WS',
          badgeClass: 'border-sky-500/25 bg-sky-500/10 text-sky-300'
        };
      case 'asset':
        return {
          label: t('accessLog.kindAssetBadge'),
          badgeClass: 'border-white/10 bg-zinc-800/80 text-zinc-300'
        };
      default:
        return {
          label: kind ? kind.toUpperCase() : '—',
          badgeClass: 'border-white/10 bg-zinc-800/80 text-zinc-300'
        };
    }
  }

  function statusBadgeClass(status: number): string {
    if (status >= 200 && status < 300) {
      return 'border-emerald-500/25 bg-emerald-500/10 text-emerald-300';
    }
    if (status >= 300 && status < 400) {
      return 'border-sky-500/25 bg-sky-500/10 text-sky-300';
    }
    if (status >= 400 && status < 500) {
      return 'border-amber-500/25 bg-amber-500/10 text-amber-300';
    }
    if (status >= 500 && status < 600) {
      return 'border-rose-500/25 bg-rose-500/10 text-rose-300';
    }
    return 'border-white/10 bg-zinc-800/80 text-zinc-300';
  }
</script>

<div class="space-y-6">
  <!-- Header -->
  <div class="flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between">
    <div class="min-w-0">
      <h1 class="text-2xl font-semibold tracking-tight text-zinc-50">{t('accessLog.title')}</h1>
      <p class="mt-1 text-sm text-zinc-400">
        {t('accessLog.subtitle')}
      </p>
    </div>

    <div class="flex flex-wrap items-center gap-2 sm:shrink-0 sm:justify-end">
      {#if lastUpdatedAt}
        <span class="font-mono-num mr-1 text-xs text-zinc-400">
          {t('accessLog.lastUpdated', { time: formatShortTime(lastUpdatedAt) })}
        </span>
      {/if}

      <div class="inline-flex min-h-[38px] items-center gap-2 rounded-xl border border-white/10 bg-zinc-900/80 px-3 max-sm:min-h-[40px]">
        <span class="text-xs font-medium text-zinc-300 whitespace-nowrap">{t('accessLog.autoRefresh')}</span>
        <Toggle
          size="sm"
          checked={autoRefresh}
          label={t('accessLog.autoRefreshAria')}
          onchange={handleToggleAutoRefresh}
        />
      </div>

      <button
        type="button"
        onclick={() => void loadLog()}
        disabled={loading}
        class="inline-flex min-h-[38px] shrink-0 cursor-pointer items-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900/80 px-3.5 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50 max-sm:min-h-[40px]"
      >
        <Icon name={loading ? 'spinner' : 'refresh'} size={14} />
        <span>{t('common.refresh')}</span>
      </button>
    </div>
  </div>

  <!-- Summary KPI Cards -->
  <section aria-label={t('accessLog.summaryAria')} class="space-y-2.5">
    <div class="grid grid-cols-2 gap-3 sm:gap-4 lg:grid-cols-5">
      <!-- p50 -->
      <Card padding="p-3.5 sm:p-5">
        <div class="flex items-center justify-between gap-2">
          <span class="truncate text-xs font-medium text-zinc-300 sm:text-sm">{t('accessLog.p50Title')}</span>
          <div
            class="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-emerald-500/25 bg-emerald-500/10 text-emerald-400 sm:h-8 sm:w-8"
          >
            <Icon name="activity" size={15} />
          </div>
        </div>
        {#if !loaded && loading}
          <div class="mt-2.5 h-8 w-20 animate-pulse rounded-lg bg-zinc-800"></div>
        {:else}
          <div class="font-mono-num mt-2 text-2xl font-semibold tracking-tight text-zinc-50 sm:mt-2.5 sm:text-3xl">
            {hasLatencySamples && summary ? formatLatencyMs(summary.p50_ms) : '—'}
          </div>
        {/if}
        <div class="mt-1.5 text-[11px] text-zinc-400 sm:mt-2 sm:text-xs">{t('accessLog.p50Sub')}</div>
      </Card>

      <!-- p95 -->
      <Card padding="p-3.5 sm:p-5">
        <div class="flex items-center justify-between gap-2">
          <span class="truncate text-xs font-medium text-zinc-300 sm:text-sm">{t('accessLog.p95Title')}</span>
          <div
            class="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-sky-500/25 bg-sky-500/10 text-sky-400 sm:h-8 sm:w-8"
          >
            <Icon name="activity" size={15} />
          </div>
        </div>
        {#if !loaded && loading}
          <div class="mt-2.5 h-8 w-20 animate-pulse rounded-lg bg-zinc-800"></div>
        {:else}
          <div class="font-mono-num mt-2 text-2xl font-semibold tracking-tight text-zinc-50 sm:mt-2.5 sm:text-3xl">
            {hasLatencySamples && summary ? formatLatencyMs(summary.p95_ms) : '—'}
          </div>
        {/if}
        <div class="mt-1.5 text-[11px] text-zinc-400 sm:mt-2 sm:text-xs">{t('accessLog.p95Sub')}</div>
      </Card>

      <!-- p99 -->
      <Card padding="p-3.5 sm:p-5">
        <div class="flex items-center justify-between gap-2">
          <span class="truncate text-xs font-medium text-zinc-300 sm:text-sm">{t('accessLog.p99Title')}</span>
          <div
            class="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-purple-500/25 bg-purple-500/10 text-purple-400 sm:h-8 sm:w-8"
          >
            <Icon name="activity" size={15} />
          </div>
        </div>
        {#if !loaded && loading}
          <div class="mt-2.5 h-8 w-20 animate-pulse rounded-lg bg-zinc-800"></div>
        {:else}
          <div class="font-mono-num mt-2 text-2xl font-semibold tracking-tight text-zinc-50 sm:mt-2.5 sm:text-3xl">
            {hasLatencySamples && summary ? formatLatencyMs(summary.p99_ms) : '—'}
          </div>
        {/if}
        <div class="mt-1.5 text-[11px] text-zinc-400 sm:mt-2 sm:text-xs">{t('accessLog.p99Sub')}</div>
      </Card>

      <!-- API Requests -->
      <Card padding="p-3.5 sm:p-5">
        <div class="flex items-center justify-between gap-2">
          <span class="truncate text-xs font-medium text-zinc-300 sm:text-sm">{t('accessLog.requestsTitle')}</span>
          <div
            class="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-white/10 bg-zinc-800/80 text-zinc-200 sm:h-8 sm:w-8"
          >
            <Icon name="server" size={15} />
          </div>
        </div>
        {#if !loaded && loading}
          <div class="mt-2.5 h-8 w-16 animate-pulse rounded-lg bg-zinc-800"></div>
        {:else}
          <div class="font-mono-num mt-2 text-2xl font-semibold tracking-tight text-zinc-50 sm:mt-2.5 sm:text-3xl">
            {summary ? summary.requests.toLocaleString('en-US') : '—'}
          </div>
        {/if}
        <div class="mt-1.5 text-[11px] text-zinc-400 sm:mt-2 sm:text-xs">{t('accessLog.requestsSub', { window: windowLabel })}</div>
      </Card>

      <!-- Errors 4xx / 5xx -->
      <Card padding="p-3.5 sm:p-5" class="col-span-2 lg:col-span-1">
        <div class="flex items-center justify-between gap-2">
          <span class="truncate text-xs font-medium text-zinc-300 sm:text-sm">{t('accessLog.errorsTitle')}</span>
          <div
            class={`flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border sm:h-8 sm:w-8 ${errorCardIconClass}`}
          >
            <Icon name="alert" size={15} />
          </div>
        </div>
        {#if !loaded && loading}
          <div class="mt-2.5 h-8 w-24 animate-pulse rounded-lg bg-zinc-800"></div>
        {:else if summary}
          <div class="font-mono-num mt-2 flex flex-wrap items-baseline gap-x-2 text-2xl font-semibold tracking-tight sm:mt-2.5 sm:text-3xl">
            <span class={errors4xx > 0 ? 'text-amber-300' : 'text-zinc-300'}>
              {errors4xx.toLocaleString('en-US')}
            </span>
            <span class="text-sm font-normal text-zinc-600">/</span>
            <span class={errors5xx > 0 ? 'text-rose-300' : 'text-zinc-300'}>
              {errors5xx.toLocaleString('en-US')}
            </span>
          </div>
        {:else}
          <div class="font-mono-num mt-2 text-2xl font-semibold tracking-tight text-zinc-50 sm:mt-2.5 sm:text-3xl">
            —
          </div>
        {/if}
        <div class="mt-1.5 text-[11px] text-zinc-400 sm:mt-2 sm:text-xs">{t('accessLog.errorsSub', { window: windowLabel })}</div>
      </Card>
    </div>

    <div class="flex flex-wrap items-center justify-between gap-x-4 gap-y-1 px-1 text-xs text-zinc-400">
      <div class="font-mono-num flex flex-wrap items-center gap-x-3 gap-y-1">
        <span>
          {t('accessLog.avgLatency')} <span class="text-zinc-200">{hasLatencySamples && summary ? formatLatencyMs(summary.avg_ms) : '—'}</span>
        </span>
        <span class="text-zinc-600">·</span>
        <span>
          {t('accessLog.maxLatency')} <span class="text-zinc-200">{hasLatencySamples && summary ? formatLatencyMs(summary.max_ms) : '—'}</span>
        </span>
      </div>
      <div class="flex items-start gap-1.5 text-[11px] text-zinc-500">
        <Icon name="info" size={13} class="mt-0.5 shrink-0" />
        <span>{t('accessLog.methodologyNote')}</span>
      </div>
    </div>
  </section>

  <!-- Error Banner -->
  {#if error}
    <div
      role="alert"
      class={`flex flex-wrap items-center justify-between gap-3 rounded-2xl border px-5 py-3.5 text-sm ${
        loaded
          ? 'border-amber-500/30 bg-amber-500/10 text-amber-200'
          : 'border-rose-500/30 bg-rose-500/10 text-rose-200'
      }`}
    >
      <div class="flex min-w-0 items-center gap-2.5">
        <Icon name="alert" size={18} class={loaded ? 'text-amber-400' : 'text-rose-400'} />
        <span class="min-w-0 break-words">
          {error}{#if loaded}<span class="ml-1.5 text-xs opacity-85">{t('accessLog.staleSuffix')}</span>{/if}
        </span>
      </div>
      <button
        type="button"
        onclick={() => void loadLog()}
        class={`inline-flex min-h-[34px] shrink-0 cursor-pointer items-center gap-1.5 rounded-xl border px-3 text-xs font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 ${
          loaded
            ? 'border-amber-400/30 bg-amber-500/15 text-amber-100 hover:bg-amber-500/25 focus-visible:ring-amber-400'
            : 'border-rose-400/30 bg-rose-500/15 text-rose-100 hover:bg-rose-500/25 focus-visible:ring-rose-400'
        }`}
      >
        <Icon name="refresh" size={14} />
        <span>{t('common.retry')}</span>
      </button>
    </div>
  {/if}

  <!-- Log Table Card -->
  <Card padding="p-0" class="overflow-hidden">
    <!-- Filter Bar -->
    <div class="flex flex-wrap items-center justify-between gap-3 border-b border-white/8 bg-zinc-950/35 px-4 py-3.5 sm:px-6">
      <div class="flex flex-wrap items-center gap-1.5" role="group" aria-label={t('accessLog.filterAria')}>
        {#each FILTER_OPTIONS as opt (opt.value)}
          {const active = $derived(selectedKind === opt.value)}
          <button
            type="button"
            aria-pressed={active}
            onclick={() => selectKind(opt.value)}
            class={`inline-flex min-h-[34px] cursor-pointer items-center rounded-lg border px-3 text-xs font-medium whitespace-nowrap transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 ${
              active
                ? 'border-emerald-500/40 bg-emerald-500/15 text-emerald-200'
                : 'border-white/10 bg-zinc-900/75 text-zinc-300 hover:border-white/20 hover:bg-zinc-800 hover:text-white'
            }`}
          >
            {t(opt.labelKey)}
          </button>
        {/each}
      </div>

      <div class="flex items-center gap-2 text-xs text-zinc-400">
        {#if loading && loaded}
          <Icon name="spinner" size={13} class="text-emerald-400" />
        {/if}
        <span class="font-mono-num rounded-full border border-white/10 bg-zinc-900 px-2.5 py-0.5 text-xs text-zinc-300">
          {tPlural(entries.length, 'accessLog.entryCount_one', 'accessLog.entryCount_other')}
        </span>
      </div>
    </div>

    {#if loading && !loaded}
      <div class="space-y-3 p-5 sm:p-6">
        <div class="mb-2 flex items-center gap-2 text-xs text-zinc-400">
          <Icon name="spinner" size={14} class="text-emerald-400" />
          <span>{t('accessLog.loading')}</span>
        </div>
        {#each [1, 2, 3, 4, 5] as n (n)}
          <div class="h-11 animate-pulse rounded-xl bg-zinc-900/80"></div>
        {/each}
      </div>
    {:else if entries.length === 0 && !error}
      <div class="flex flex-col items-center justify-center px-6 py-14 text-center">
        <div
          class="mb-3.5 flex h-12 w-12 items-center justify-center rounded-2xl border border-white/10 bg-zinc-900 text-zinc-400"
        >
          <Icon name="log" size={22} />
        </div>
        <h2 class="text-sm font-semibold text-zinc-100">{t('accessLog.emptyTitle')}</h2>
        <p class="mt-1.5 max-w-sm text-xs leading-relaxed text-zinc-400">
          {#if selectedKind}
            {t('accessLog.emptyFiltered')}
          {:else}
            {t('accessLog.emptyAll')}
          {/if}
        </p>
      </div>
    {:else if entries.length > 0}
      <!-- Desktop table -->
      <div class="hidden overflow-x-auto md:block">
        <table class="w-full min-w-[920px] text-left text-sm">
          <thead>
            <tr class="border-b border-white/8 bg-zinc-950/45 text-xs font-medium text-zinc-400">
              <th class="px-5 py-3 sm:px-6 whitespace-nowrap">{t('accessLog.colTime')}</th>
              <th class="px-3 py-3 whitespace-nowrap">{t('accessLog.colMethod')}</th>
              <th class="px-3 py-3">{t('accessLog.colPath')}</th>
              <th class="px-3 py-3 whitespace-nowrap">{t('accessLog.colKind')}</th>
              <th class="px-3 py-3 whitespace-nowrap">{t('accessLog.colStatus')}</th>
              <th class="px-3 py-3 text-right whitespace-nowrap">{t('accessLog.colLatency')}</th>
              <th class="px-3 py-3 text-right whitespace-nowrap">{t('accessLog.colSize')}</th>
              <th class="px-3 py-3 whitespace-nowrap">{t('accessLog.colUser')}</th>
              <th class="px-5 py-3 sm:px-6 whitespace-nowrap">{t('accessLog.colIp')}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-white/6">
            {#each entries as entry (entry.id)}
              {const kmeta = $derived(kindMeta(entry.kind))}
              {const fullPath = $derived(fullRequestPath(entry))}
              <tr class="transition-colors hover:bg-white/4">
                <td
                  class="font-mono-num px-5 py-3 text-xs text-zinc-400 whitespace-nowrap sm:px-6"
                  title={formatDateTime(entry.time)}
                >
                  {formatEntryClock(entry.time)}
                </td>

                <td class="px-3 py-3 whitespace-nowrap">
                  <span
                    class={`font-mono-num inline-flex items-center rounded border px-1.5 py-0.5 text-[11px] font-semibold ${methodBadgeClass(entry.method)}`}
                  >
                    {entry.method}
                  </span>
                </td>

                <td class="max-w-[420px] px-3 py-3">
                  <div class="font-mono-num line-clamp-2 min-w-0 break-all text-xs leading-relaxed" title={fullPath}>
                    <span class="text-zinc-100">{entry.path}</span>{#if entry.query}<span class="text-zinc-500">?{entry.query}</span>{/if}
                  </div>
                </td>

                <td class="px-3 py-3 whitespace-nowrap">
                  <span
                    class={`inline-flex items-center rounded-full border px-2 py-0.5 text-[11px] font-medium ${kmeta.badgeClass}`}
                  >
                    {kmeta.label}
                  </span>
                </td>

                <td class="px-3 py-3 whitespace-nowrap">
                  <span
                    class={`font-mono-num inline-flex items-center rounded border px-1.5 py-0.5 text-[11px] font-semibold ${statusBadgeClass(entry.status)}`}
                  >
                    {entry.status}
                  </span>
                </td>

                <td class="font-mono-num px-3 py-3 text-right text-xs text-zinc-200 whitespace-nowrap">
                  {formatLatencyMs(entry.duration_ms)}
                </td>

                <td class="font-mono-num px-3 py-3 text-right text-xs text-zinc-300 whitespace-nowrap">
                  {formatBytes(entry.bytes)}
                </td>

                <td class="max-w-[140px] truncate px-3 py-3 text-xs text-zinc-300" title={entry.user || undefined}>
                  {entry.user || '—'}
                </td>

                <td
                  class="font-mono-num max-w-[180px] truncate px-5 py-3 text-xs text-zinc-400 whitespace-nowrap sm:px-6"
                  title={entry.ip || undefined}
                >
                  {entry.ip || '—'}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>

      <!-- Mobile cards -->
      <div class="divide-y divide-white/8 md:hidden">
        {#each entries as entry (entry.id)}
          {const kmeta = $derived(kindMeta(entry.kind))}
          {const fullPath = $derived(fullRequestPath(entry))}
          <div class="space-y-2.5 p-4">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="flex flex-wrap items-center gap-1.5">
                <span
                  class={`font-mono-num inline-flex items-center rounded border px-1.5 py-0.5 text-[10px] font-semibold ${methodBadgeClass(entry.method)}`}
                >
                  {entry.method}
                </span>
                <span
                  class={`inline-flex items-center rounded-full border px-2 py-0.5 text-[10px] font-medium ${kmeta.badgeClass}`}
                >
                  {kmeta.label}
                </span>
                <span
                  class={`font-mono-num inline-flex items-center rounded border px-1.5 py-0.5 text-[10px] font-semibold ${statusBadgeClass(entry.status)}`}
                >
                  {entry.status}
                </span>
              </div>
              <span
                class="font-mono-num text-[11px] text-zinc-400 whitespace-nowrap"
                title={formatDateTime(entry.time)}
              >
                {formatEntryClock(entry.time)}
              </span>
            </div>

            <div class="font-mono-num line-clamp-2 min-w-0 break-all text-xs leading-relaxed" title={fullPath}>
              <span class="text-zinc-100">{entry.path}</span>{#if entry.query}<span class="text-zinc-500">?{entry.query}</span>{/if}
            </div>

            <div class="grid grid-cols-2 gap-x-3 gap-y-2 rounded-xl border border-white/6 bg-zinc-950/55 px-3 py-2 text-[11px]">
              <div class="min-w-0">
                <span class="text-zinc-500">{t('accessLog.colLatency')}</span>
                <span class="font-mono-num ml-1.5 text-zinc-200">{formatLatencyMs(entry.duration_ms)}</span>
              </div>
              <div class="min-w-0">
                <span class="text-zinc-500">{t('accessLog.colSize')}</span>
                <span class="font-mono-num ml-1.5 text-zinc-200">{formatBytes(entry.bytes)}</span>
              </div>
              <div class="min-w-0 truncate">
                <span class="text-zinc-500">{t('accessLog.colUser')}</span>
                <span class="ml-1.5 text-zinc-300" title={entry.user || undefined}>{entry.user || '—'}</span>
              </div>
              <div class="min-w-0 break-all">
                <span class="text-zinc-500">{t('accessLog.colIp')}</span>
                <span class="font-mono-num ml-1.5 text-zinc-400" title={entry.ip || undefined}>{entry.ip || '—'}</span>
              </div>
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </Card>
</div>
