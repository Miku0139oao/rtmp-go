<script lang="ts">
  import { onMount } from 'svelte';
  import { api, ApiError } from '../lib/api';
  import Card from '../lib/components/Card.svelte';
  import CopyButton from '../lib/components/CopyButton.svelte';
  import Icon from '../lib/components/Icon.svelte';
  import StatusBadge from '../lib/components/StatusBadge.svelte';
  import { formatBytes, formatDateTime, formatShortTime } from '../lib/format';
  import { t, tPlural, type MessageKey } from '../lib/i18n/index.svelte';
  import { authStore } from '../lib/stores/auth.svelte';
  import { router } from '../lib/stores/router.svelte';
  import { streamsStore } from '../lib/stores/streams.svelte';
  import { toast } from '../lib/stores/toast.svelte';
  import type {
    RecordingUpload,
    RecordingUploadCounts,
    RecordingUploadState,
    ServerInfo
  } from '../lib/types';

  type StateFilter = '' | RecordingUploadState;

  const PAGE_LIMIT = 50;
  const POLL_INTERVAL_MS = 5000;
  const ACTION_POLL_WINDOW_MS = 15000;

  const EMPTY_COUNTS: RecordingUploadCounts = {
    pending: 0,
    uploading: 0,
    uploaded: 0,
    failed: 0
  };

  interface FilterTab {
    value: StateFilter;
    labelKey: MessageKey;
    dotClass: string;
    activeClass: string;
    countClass: string;
  }

  const FILTER_TABS: readonly FilterTab[] = [
    {
      value: '',
      labelKey: 'recordings.filterAll',
      dotClass: 'bg-zinc-300',
      activeClass: 'border-emerald-500/45 bg-emerald-500/12 text-emerald-100',
      countClass: 'text-zinc-50'
    },
    {
      value: 'pending',
      labelKey: 'recordings.filterPending',
      dotClass: 'bg-amber-400',
      activeClass: 'border-amber-500/45 bg-amber-500/12 text-amber-100',
      countClass: 'text-amber-300'
    },
    {
      value: 'uploading',
      labelKey: 'recordings.filterUploading',
      dotClass: 'bg-sky-400',
      activeClass: 'border-sky-500/45 bg-sky-500/12 text-sky-100',
      countClass: 'text-sky-300'
    },
    {
      value: 'uploaded',
      labelKey: 'recordings.filterUploaded',
      dotClass: 'bg-emerald-400',
      activeClass: 'border-emerald-500/45 bg-emerald-500/12 text-emerald-100',
      countClass: 'text-emerald-300'
    },
    {
      value: 'failed',
      labelKey: 'recordings.filterFailed',
      dotClass: 'bg-rose-400',
      activeClass: 'border-rose-500/45 bg-rose-500/12 text-rose-100',
      countClass: 'text-rose-300'
    }
  ];

  let serverInfo = $state<ServerInfo | null>(null);
  let recordings = $state<RecordingUpload[]>([]);
  let counts = $state<RecordingUploadCounts>({ ...EMPTY_COUNTS });
  let total = $state(0);
  let limit = $state(PAGE_LIMIT);
  let offset = $state(0);
  let selectedState = $state<StateFilter>('');

  let loading = $state(true);
  let loaded = $state(false);
  let loadError = $state<string | null>(null);
  let lastUpdatedAt = $state<number | null>(null);

  let retryingIds = $state<Record<number, boolean>>({});
  let retryErrors = $state<Record<number, string>>({});

  let documentVisible = $state(typeof document !== 'undefined' ? !document.hidden : true);
  let actionActive = $state(false);

  let requestSeq = 0;
  let serverInfoSeq = 0;
  let inFlight = false;
  let destroyed = false;
  let actionTimer: ReturnType<typeof setTimeout> | null = null;

  const isAdmin = $derived(authStore.isAdmin);
  const cloudEnabled = $derived(serverInfo?.record_cloud_enabled === true);
  const cloudDisabledBanner = $derived(serverInfo !== null && !serverInfo.record_cloud_enabled);
  const totalAll = $derived(
    counts.pending + counts.uploading + counts.uploaded + counts.failed
  );
  const hasActiveWork = $derived(
    counts.pending > 0 ||
      counts.uploading > 0 ||
      recordings.some((r) => r.state === 'pending' || r.state === 'uploading')
  );
  const shouldPoll = $derived(loaded && documentVisible && (hasActiveWork || actionActive));

  const liveRecordingCount = $derived(
    streamsStore.items.filter((s) => s.recording?.state === 'recording').length
  );

  const rangeStart = $derived(total === 0 || recordings.length === 0 ? 0 : offset + 1);
  const rangeEnd = $derived(total === 0 || recordings.length === 0 ? 0 : offset + recordings.length);
  const canPrev = $derived(offset > 0 && !loading);
  const canNext = $derived(offset + recordings.length < total && !loading);

  function countForTab(value: StateFilter): number {
    switch (value) {
      case 'pending':
        return counts.pending;
      case 'uploading':
        return counts.uploading;
      case 'uploaded':
        return counts.uploaded;
      case 'failed':
        return counts.failed;
      default:
        return totalAll;
    }
  }

  function normalizeCounts(raw: Partial<RecordingUploadCounts> | undefined | null): RecordingUploadCounts {
    const num = (v: unknown): number =>
      typeof v === 'number' && Number.isFinite(v) && v >= 0 ? v : 0;
    return {
      pending: num(raw?.pending),
      uploading: num(raw?.uploading),
      uploaded: num(raw?.uploaded),
      failed: num(raw?.failed)
    };
  }

  function badgeMeta(row: RecordingUpload): {
    label: string;
    description: string;
    dotClass: string;
    badgeClass: string;
    pulse: boolean;
  } {
    switch (row.state) {
      case 'uploading':
        return {
          label: t('recordings.state.uploading.label'),
          description: t('recordings.state.uploading.desc'),
          dotClass: 'bg-sky-400',
          badgeClass: 'border-sky-500/30 bg-sky-500/12 text-sky-300',
          pulse: true
        };
      case 'uploaded':
        return {
          label: t('recordings.state.uploaded.label'),
          description: t('recordings.state.uploaded.desc'),
          dotClass: 'bg-emerald-400',
          badgeClass: 'border-emerald-500/30 bg-emerald-500/12 text-emerald-300',
          pulse: false
        };
      case 'failed':
        return {
          label: t('recordings.state.failed.label'),
          description: t('recordings.state.failed.desc'),
          dotClass: 'bg-rose-400',
          badgeClass: 'border-rose-500/30 bg-rose-500/12 text-rose-300',
          pulse: false
        };
      default:
        if (row.attempts > 0) {
          return {
            label: t('recordings.state.pendingRetry.label'),
            description: t('recordings.state.pendingRetry.desc'),
            dotClass: 'bg-amber-400',
            badgeClass: 'border-amber-500/30 bg-amber-500/12 text-amber-300',
            pulse: false
          };
        }
        return {
          label: t('recordings.state.pending.label'),
          description: t('recordings.state.pending.desc'),
          dotClass: 'bg-amber-400',
          badgeClass: 'border-amber-500/30 bg-amber-500/12 text-amber-300',
          pulse: false
        };
    }
  }

  function formatAttempts(row: RecordingUpload): string {
    const max = serverInfo?.record_cloud_max_attempts;
    if (typeof max === 'number' && max > 0) {
      return t('recordings.attemptsRatio', { attempts: row.attempts, max });
    }
    return tPlural(row.attempts, 'recordings.attemptsLabel_one', 'recordings.attemptsLabel_other', {
      attempts: row.attempts
    });
  }

  function formatAttemptsSummary(row: RecordingUpload): string {
    const max = serverInfo?.record_cloud_max_attempts;
    if (typeof max === 'number' && max > 0) {
      return t('recordings.attemptsShortRatio', { attempts: row.attempts, max });
    }
    return tPlural(row.attempts, 'recordings.attemptsLabel_one', 'recordings.attemptsLabel_other', {
      attempts: row.attempts
    });
  }

  function formatTimeRange(startedAt: string, endedAt: string): { start: string; end: string | null } {
    const start = formatDateTime(startedAt);
    const end = formatDateTime(endedAt);
    if (start === end || end === '—') {
      return { start, end: null };
    }
    return { start, end };
  }

  function mapRetryError(err: unknown): { message: string; refreshInfo?: boolean; refreshList?: boolean } {
    if (err instanceof ApiError) {
      if (err.status === 409) {
        const raw = err.message.trim().toLowerCase();
        if (raw === 'cloud recording is not enabled') {
          return { message: t('recordings.errRetryCloudDisabled'), refreshInfo: true };
        }
        if (raw === 'only failed uploads can be retried') {
          return { message: t('recordings.errRetryNotFailed'), refreshList: true };
        }
        if (raw === 'local recording file is missing') {
          return { message: t('recordings.errRetryLocalMissing') };
        }
      }
      if (err.message) {
        return { message: err.message };
      }
    } else if (err instanceof Error && err.message) {
      return { message: err.message };
    }
    return { message: t('recordings.errRetryGeneric') };
  }

  function markActionActive() {
    actionActive = true;
    if (actionTimer) clearTimeout(actionTimer);
    actionTimer = setTimeout(() => {
      actionTimer = null;
      if (!destroyed) {
        actionActive = false;
      }
    }, ACTION_POLL_WINDOW_MS);
  }

  function pruneRetryErrors(nextRows: RecordingUpload[]) {
    if (Object.keys(retryErrors).length === 0) return;
    const failedIds = new Set(nextRows.filter((r) => r.state === 'failed').map((r) => r.id));
    let changed = false;
    const next: Record<number, string> = {};
    for (const [key, msg] of Object.entries(retryErrors)) {
      const id = Number(key);
      if (failedIds.has(id)) {
        next[id] = msg;
      } else {
        changed = true;
      }
    }
    if (changed) {
      retryErrors = next;
    }
  }

  async function loadServerInfo() {
    const seq = ++serverInfoSeq;
    try {
      const info = await api.getServerInfo();
      if (destroyed || seq !== serverInfoSeq) return;
      serverInfo = info;
    } catch (err) {
      if (destroyed || seq !== serverInfoSeq) return;
      if (err instanceof ApiError && err.status === 401) return;
      // Keep the recordings list usable even if server-info fails transiently.
    }
  }

  async function loadRecordings(
    options: {
      silent?: boolean;
      force?: boolean;
      nextOffset?: number;
      nextState?: StateFilter;
    } = {}
  ) {
    const {
      silent = false,
      force = false,
      nextOffset = offset,
      nextState = selectedState
    } = options;
    if (silent && !force && inFlight) return;

    const seq = ++requestSeq;
    inFlight = true;
    if (!silent) {
      loading = true;
    }

    try {
      const query = (pageOffset: number) =>
        api.listRecordings({
          limit,
          offset: pageOffset,
          state: nextState
        });

      let res = await query(nextOffset);
      if (destroyed || seq !== requestSeq) return;

      let nextRows = Array.isArray(res.recordings) ? res.recordings : [];
      let nextTotal =
        typeof res.total === 'number' && Number.isFinite(res.total) ? res.total : nextRows.length;
      const nextLimit = typeof res.limit === 'number' && res.limit > 0 ? res.limit : limit;
      let resolvedOffset =
        typeof res.offset === 'number' && res.offset >= 0 ? res.offset : nextOffset;

      if (nextRows.length === 0 && nextTotal > 0 && resolvedOffset > 0) {
        const lastOffset = Math.floor((nextTotal - 1) / nextLimit) * nextLimit;
        if (lastOffset !== resolvedOffset) {
          res = await query(lastOffset);
          if (destroyed || seq !== requestSeq) return;
          nextRows = Array.isArray(res.recordings) ? res.recordings : [];
          nextTotal =
            typeof res.total === 'number' && Number.isFinite(res.total)
              ? res.total
              : nextRows.length;
          resolvedOffset =
            typeof res.offset === 'number' && res.offset >= 0 ? res.offset : lastOffset;
        }
      }

      recordings = nextRows;
      total = nextTotal;
      limit = nextLimit;
      offset = resolvedOffset;
      counts = normalizeCounts(res.counts);
      pruneRetryErrors(nextRows);
      loaded = true;
      loadError = null;
      lastUpdatedAt = Date.now();
    } catch (err) {
      if (destroyed || seq !== requestSeq) return;
      if (err instanceof ApiError && err.status === 401) return;
      loadError = err instanceof Error ? err.message : t('recordings.errLoad');
    } finally {
      if (!destroyed && seq === requestSeq) {
        inFlight = false;
        loading = false;
      }
    }
  }

  function selectState(nextState: StateFilter) {
    if (selectedState === nextState && offset === 0) return;
    selectedState = nextState;
    offset = 0;
    void loadRecordings({ nextOffset: 0, nextState });
  }

  function handleRefresh() {
    void loadServerInfo();
    void loadRecordings({ force: true });
  }

  function handlePrevPage() {
    if (!canPrev) return;
    void loadRecordings({ nextOffset: Math.max(0, offset - limit), force: true });
  }

  function handleNextPage() {
    if (!canNext) return;
    void loadRecordings({ nextOffset: offset + limit, force: true });
  }

  async function handleRetry(row: RecordingUpload) {
    if (!cloudEnabled || row.state !== 'failed' || retryingIds[row.id]) return;

    retryingIds = { ...retryingIds, [row.id]: true };
    if (retryErrors[row.id]) {
      const nextErr = { ...retryErrors };
      delete nextErr[row.id];
      retryErrors = nextErr;
    }

    try {
      const res = await api.retryRecording(row.id);
      if (destroyed) return;
      const updated = res.recording;
      recordings = recordings.map((item) => (item.id === updated.id ? updated : item));
      if (row.state === 'failed' && updated.state === 'pending') {
        counts = {
          ...counts,
          failed: Math.max(0, counts.failed - 1),
          pending: counts.pending + 1
        };
      }
      toast.success(t('recordings.toastRetried', { filename: updated.filename || row.filename }));
      markActionActive();
      void loadRecordings({ silent: true, force: true });
    } catch (err) {
      if (destroyed) return;
      if (err instanceof ApiError && err.status === 401) return;
      const mapped = mapRetryError(err);
      retryErrors = { ...retryErrors, [row.id]: mapped.message };
      toast.error(mapped.message);
      if (mapped.refreshInfo) {
        void loadServerInfo();
      }
      if (mapped.refreshList) {
        void loadRecordings({ silent: true, force: true });
      }
    } finally {
      if (!destroyed) {
        const nextBusy = { ...retryingIds };
        delete nextBusy[row.id];
        retryingIds = nextBusy;
      }
    }
  }

  function goToStreams(event: MouseEvent) {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) {
      return;
    }
    event.preventDefault();
    router.navigate('/streams');
  }

  function goToSettings(event: MouseEvent) {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) {
      return;
    }
    event.preventDefault();
    router.navigate('/settings');
  }

  onMount(() => {
    void loadServerInfo();
    void loadRecordings({ nextOffset: 0, nextState: '' });

    const onVisibilityChange = () => {
      const visible = !document.hidden;
      documentVisible = visible;
      if (visible) {
        if (serverInfo === null) {
          void loadServerInfo();
        }
        void loadRecordings({ silent: true });
      }
    };
    document.addEventListener('visibilitychange', onVisibilityChange);

    return () => {
      destroyed = true;
      document.removeEventListener('visibilitychange', onVisibilityChange);
      if (actionTimer) {
        clearTimeout(actionTimer);
        actionTimer = null;
      }
    };
  });

  $effect(() => {
    if (!shouldPoll) return;
    const timer = setInterval(() => {
      if (!document.hidden && !inFlight) {
        void loadRecordings({ silent: true });
      }
    }, POLL_INTERVAL_MS);
    return () => clearInterval(timer);
  });
</script>

<div class="space-y-6">
  <!-- Header -->
  <div class="flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between">
    <div class="min-w-0">
      <h1 class="text-2xl font-semibold tracking-tight text-zinc-50">{t('recordings.title')}</h1>
      <p class="mt-1 text-sm text-zinc-400">
        {t('recordings.subtitle')}
      </p>
    </div>

    <div class="flex flex-wrap items-center gap-2 sm:shrink-0 sm:justify-end">
      {#if shouldPoll}
        <span
          class="inline-flex items-center gap-1.5 rounded-full border border-sky-500/25 bg-sky-500/10 px-2.5 py-1 text-[11px] font-medium text-sky-300"
        >
          <span class="relative inline-flex h-2 w-2 shrink-0 items-center justify-center" aria-hidden="true">
            <span class="animate-live-ping absolute inline-flex h-full w-full rounded-full bg-sky-400"></span>
            <span class="relative inline-flex h-1.5 w-1.5 rounded-full bg-sky-400"></span>
          </span>
          <span>{t('recordings.autoPolling')}</span>
        </span>
      {/if}

      {#if lastUpdatedAt}
        <span class="font-mono-num mr-1 text-xs text-zinc-400">
          {t('recordings.lastUpdated', { time: formatShortTime(lastUpdatedAt) })}
        </span>
      {/if}

      {#if isAdmin}
        <a
          href="/settings"
          onclick={goToSettings}
          class="inline-flex min-h-[38px] shrink-0 items-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900/80 px-3.5 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:min-h-[40px]"
        >
          <Icon name="settings" size={14} />
          <span>{t('recordings.settingsBtn')}</span>
        </a>
      {/if}

      <button
        type="button"
        onclick={handleRefresh}
        disabled={loading}
        class="inline-flex min-h-[38px] shrink-0 cursor-pointer items-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900/80 px-3.5 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50 max-sm:min-h-[40px]"
      >
        <Icon name={loading ? 'spinner' : 'refresh'} size={14} />
        <span>{t('common.refresh')}</span>
      </button>
    </div>
  </div>

  <!-- Cloud Status Banner / Metadata -->
  {#if cloudDisabledBanner}
    <div
      role="status"
      class="flex flex-col gap-3 rounded-2xl border border-amber-500/30 bg-amber-500/10 px-4 py-3.5 text-sm text-amber-100 sm:flex-row sm:items-center sm:justify-between sm:px-5"
    >
      <div class="flex min-w-0 items-start gap-3">
        <Icon name="info" size={18} class="mt-0.5 shrink-0 text-amber-400" />
        <div class="min-w-0 space-y-0.5">
          <div class="font-medium text-amber-100">{t('recordings.cloudDisabledTitle')}</div>
          <p class="text-xs leading-relaxed text-amber-200/90">
            {t('recordings.cloudDisabledDesc')}
          </p>
        </div>
      </div>

      {#if isAdmin}
        <a
          href="/settings"
          onclick={goToSettings}
          class="inline-flex min-h-[38px] shrink-0 items-center justify-center gap-1.5 rounded-xl border border-amber-400/35 bg-amber-500/15 px-3.5 text-xs font-medium whitespace-nowrap text-amber-100 transition-colors hover:bg-amber-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-amber-400 max-sm:min-h-[40px] max-sm:w-full"
        >
          <Icon name="settings" size={14} />
          <span>{t('recordings.goToSettings')}</span>
        </a>
      {/if}
    </div>
  {:else if cloudEnabled && serverInfo}
    <div
      class="flex flex-wrap items-center gap-x-4 gap-y-2 rounded-2xl border border-white/8 bg-zinc-900/60 px-4 py-3 text-xs text-zinc-300 sm:px-5"
    >
      <span
        class="inline-flex items-center gap-1.5 rounded-full border border-emerald-500/30 bg-emerald-500/10 px-2.5 py-0.5 font-medium text-emerald-300"
      >
        <Icon name="cloud" size={13} />
        <span>{t('recordings.cloudActiveBadge')}</span>
      </span>

      {#if isAdmin && serverInfo.record_cloud_remote}
        <div class="flex max-w-full min-w-0 items-center gap-1.5">
          <span class="shrink-0 text-zinc-400">{t('recordings.cloudRemoteLabel')}</span>
          <code
            class="font-mono-num min-w-0 flex-1 truncate rounded border border-white/8 bg-zinc-950/80 px-2 py-0.5 text-[11px] text-zinc-200 sm:flex-initial sm:max-w-[360px]"
            title={serverInfo.record_cloud_remote}
          >
            {serverInfo.record_cloud_remote}
          </code>
          <CopyButton
            value={serverInfo.record_cloud_remote}
            label={t('recordings.cloudRemoteCopyAria')}
            compact
            variant="ghost"
          />
        </div>
      {/if}

      {#if serverInfo.record_cloud_keep_local}
        <span class="inline-flex items-center gap-1.5 text-zinc-300">
          <Icon name="info" size={13} class="text-zinc-400" />
          <span>{t('recordings.cloudKeepLocalHint')}</span>
        </span>
      {:else if isAdmin}
        <span class="inline-flex items-center gap-1.5 text-zinc-400">
          <Icon name="info" size={13} class="text-zinc-500" />
          <span>{t('recordings.cloudDeleteLocalHint')}</span>
        </span>
      {/if}

      {#if isAdmin && serverInfo.record_cloud_max_attempts}
        <span class="font-mono-num text-zinc-400">
          {t('recordings.cloudMaxAttemptsHint', { count: serverInfo.record_cloud_max_attempts })}
        </span>
      {/if}
    </div>
  {/if}

  <!-- Subtle live recording hint -->
  {#if liveRecordingCount > 0}
    <div
      class="flex flex-wrap items-center justify-between gap-2 rounded-2xl border border-rose-500/20 bg-rose-500/8 px-4 py-2.5 text-xs text-rose-200 sm:px-5"
    >
      <div class="flex min-w-0 items-center gap-2">
        <span class="relative inline-flex h-2 w-2 shrink-0 items-center justify-center" aria-hidden="true">
          <span class="animate-live-ping absolute inline-flex h-full w-full rounded-full bg-rose-400"></span>
          <span class="relative inline-flex h-1.5 w-1.5 rounded-full bg-rose-400"></span>
        </span>
        <span class="min-w-0">
          {tPlural(
            liveRecordingCount,
            'recordings.liveRecordingHint_one',
            'recordings.liveRecordingHint_other'
          )}
        </span>
      </div>
      <a
        href="/streams"
        onclick={goToStreams}
        class="inline-flex shrink-0 items-center gap-1 rounded-lg border border-rose-400/25 bg-rose-500/12 px-2.5 py-1 text-[11px] font-medium text-rose-100 transition-colors hover:bg-rose-500/22 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400/70"
      >
        <span>{t('recordings.liveRecordingLink')}</span>
        <Icon name="chevron-right" size={12} />
      </a>
    </div>
  {/if}

  <!-- Summary Chips / Filter Tabs -->
  <div
    role="group"
    aria-label={t('recordings.summaryAria')}
    class="grid grid-cols-2 gap-2.5 sm:grid-cols-3 lg:grid-cols-5"
  >
    {#each FILTER_TABS as tab (tab.value)}
      {const active = $derived(selectedState === tab.value)}
      {const tabCount = $derived(countForTab(tab.value))}
      <button
        type="button"
        aria-pressed={active}
        onclick={() => selectState(tab.value)}
        class={`flex min-h-[58px] cursor-pointer items-center justify-between gap-3 rounded-2xl border px-4 py-3 text-left transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 ${
          tab.value === '' ? 'col-span-2 sm:col-span-1' : ''
        } ${
          active
            ? tab.activeClass
            : 'border-white/8 bg-zinc-900/65 text-zinc-300 hover:border-white/18 hover:bg-zinc-900'
        }`}
      >
        <div class="flex min-w-0 items-center gap-2">
          <span class={`h-2 w-2 shrink-0 rounded-full ${tab.dotClass}`} aria-hidden="true"></span>
          <span class="truncate text-xs font-medium">{t(tab.labelKey)}</span>
        </div>
        {#if !loaded && loading}
          <span class="h-5 w-8 animate-pulse rounded bg-zinc-800"></span>
        {:else}
          <span class={`font-mono-num text-lg font-semibold ${active ? tab.countClass : 'text-zinc-200'}`}>
            {tabCount.toLocaleString('en-US')}
          </span>
        {/if}
      </button>
    {/each}
  </div>

  <!-- Error Banner -->
  {#if loadError}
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
          {loadError}{#if loaded}<span class="ml-1.5 text-xs opacity-85">{t('recordings.staleSuffix')}</span>{/if}
        </span>
      </div>
      <button
        type="button"
        onclick={handleRefresh}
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

  <!-- Recordings Table Card -->
  <Card padding="p-0" class="overflow-hidden">
    <div class="flex flex-wrap items-center justify-between gap-2 border-b border-white/8 bg-zinc-950/35 px-4 py-3 sm:px-6">
      <div class="flex items-center gap-2 text-xs text-zinc-400">
        <Icon name="video" size={15} class="text-zinc-400" />
        <span class="font-medium text-zinc-200">
          {#if selectedState === 'pending'}
            {t('recordings.filterPending')}
          {:else if selectedState === 'uploading'}
            {t('recordings.filterUploading')}
          {:else if selectedState === 'uploaded'}
            {t('recordings.filterUploaded')}
          {:else if selectedState === 'failed'}
            {t('recordings.filterFailed')}
          {:else}
            {t('recordings.filterAll')}
          {/if}
        </span>
      </div>

      <div class="flex items-center gap-2 text-xs text-zinc-400">
        {#if loading && loaded}
          <Icon name="spinner" size={13} class="text-emerald-400" />
        {/if}
        <span class="font-mono-num rounded-full border border-white/10 bg-zinc-900 px-2.5 py-0.5 text-xs text-zinc-300">
          {tPlural(total, 'recordings.totalCount_one', 'recordings.totalCount_other')}
        </span>
      </div>
    </div>

    {#if loading && !loaded}
      <div class="space-y-3 p-5 sm:p-6">
        <div class="mb-2 flex items-center gap-2 text-xs text-zinc-400">
          <Icon name="spinner" size={14} class="text-emerald-400" />
          <span>{t('recordings.loading')}</span>
        </div>
        {#each [1, 2, 3, 4, 5] as n (n)}
          <div class="h-12 animate-pulse rounded-xl bg-zinc-900/80"></div>
        {/each}
      </div>
    {:else if recordings.length === 0 && !loadError}
      <div class="flex flex-col items-center justify-center px-6 py-14 text-center">
        <div
          class="mb-3.5 flex h-12 w-12 items-center justify-center rounded-2xl border border-white/10 bg-zinc-900 text-zinc-400"
        >
          <Icon name="video" size={22} />
        </div>
        <h2 class="text-sm font-semibold text-zinc-100">{t('recordings.emptyTitle')}</h2>
        <p class="mt-1.5 max-w-sm text-xs leading-relaxed text-zinc-400">
          {selectedState ? t('recordings.emptyFiltered') : t('recordings.emptyAll')}
        </p>
        {#if selectedState}
          <button
            type="button"
            onclick={() => selectState('')}
            class="mt-4 inline-flex min-h-[36px] cursor-pointer items-center gap-1.5 rounded-xl border border-white/12 bg-zinc-900 px-3.5 text-xs font-medium text-zinc-200 transition-colors hover:border-white/25 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
          >
            <span>{t('recordings.showAll')}</span>
          </button>
        {/if}
      </div>
    {:else if recordings.length > 0}
      <!-- Desktop table (fits cleanly at 1280px+ with zero horizontal scroll) -->
      <div class="hidden xl:block">
        <table class="w-full table-fixed text-left text-sm">
          <colgroup>
            <col class="w-[136px] 2xl:w-[148px]" />
            <col class="w-[21%]" />
            <col class="w-[78px]" />
            <col class="w-[166px]" />
            <col />
            <col class="w-[120px] 2xl:w-[128px]" />
          </colgroup>
          <thead>
            <tr class="border-b border-white/8 bg-zinc-950/45 text-xs font-medium text-zinc-400">
              <th class="py-3 pr-1.5 pl-4 whitespace-nowrap 2xl:pr-2 2xl:pl-6">{t('recordings.colStatus')}</th>
              <th class="px-2 py-3 whitespace-nowrap">{t('recordings.colRecording')}</th>
              <th class="px-2 py-3 text-right whitespace-nowrap">{t('recordings.colSize')}</th>
              <th class="px-2 py-3 whitespace-nowrap">{t('recordings.colTimeRange')}</th>
              <th class="px-2 py-3 whitespace-nowrap">{t('recordings.colResult')}</th>
              <th class="py-3 pr-4 pl-1.5 text-right whitespace-nowrap 2xl:pr-6 2xl:pl-2">{t('recordings.colActions')}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-white/6">
            {#each recordings as row (row.id)}
              {const meta = $derived(badgeMeta(row))}
              {const range = $derived(formatTimeRange(row.started_at, row.ended_at))}
              {const retrying = $derived(Boolean(retryingIds[row.id]))}
              {const rowRetryError = $derived(retryErrors[row.id])}
              <tr class="align-top transition-colors hover:bg-white/4">
                <td class="py-3.5 pr-1.5 pl-4 whitespace-nowrap 2xl:pr-2 2xl:pl-6">
                  <StatusBadge
                    label={meta.label}
                    description={meta.description}
                    dotClass={meta.dotClass}
                    badgeClass={meta.badgeClass}
                    pulse={meta.pulse}
                  />
                </td>

                <td class="px-2 py-3.5">
                  <div class="min-w-0 space-y-1">
                    <div
                      class="font-mono-num truncate text-xs font-medium text-zinc-100"
                      title={row.filename}
                    >
                      {row.filename}
                    </div>
                    {#if row.stream_key_title}
                      <div
                        class="truncate text-[11px] font-medium text-zinc-300"
                        title={row.stream_key_title}
                      >
                        {row.stream_key_title}
                      </div>
                    {/if}
                    {#if row.app_name || (isAdmin && row.username)}
                      <div class="flex min-w-0 items-center gap-1.5 text-[11px]">
                        {#if row.app_name}
                          <span
                            class="font-mono-num min-w-0 max-w-[55%] truncate rounded bg-zinc-800/85 px-1.5 py-0 text-[10px] text-zinc-300"
                            title={row.app_name}
                          >
                            {row.app_name}
                          </span>
                        {/if}
                        {#if isAdmin && row.username}
                          <span
                            class="min-w-0 truncate text-zinc-400"
                            title={row.username}
                          >
                            {row.username}
                          </span>
                        {/if}
                      </div>
                    {/if}
                  </div>
                </td>

                <td class="font-mono-num px-2 py-3.5 text-right text-xs text-zinc-200 whitespace-nowrap">
                  {formatBytes(row.size_bytes)}
                </td>

                <td class="font-mono-num px-2 py-3.5 text-[11px] leading-relaxed text-zinc-300 whitespace-nowrap">
                  <div>{range.start}</div>
                  {#if range.end}
                    <div class="text-zinc-500">→ {range.end}</div>
                  {/if}
                </td>

                <td class="px-2 py-3.5">
                  <div class="min-w-0 space-y-1.5">
                    <div class="flex flex-wrap items-center gap-x-2 gap-y-0.5">
                      <span class="font-mono-num text-xs text-zinc-200 whitespace-nowrap">
                        {formatAttemptsSummary(row)}
                      </span>
                      {#if row.local_deleted}
                        <span class="text-[11px] text-zinc-500 whitespace-nowrap">
                          {t('recordings.localDeletedHint')}
                        </span>
                      {:else if row.state === 'uploaded'}
                        <span class="text-[11px] text-zinc-400 whitespace-nowrap">
                          {t('recordings.localKeptHint')}
                        </span>
                      {/if}
                    </div>

                    {#if row.uploaded_at}
                      <div class="font-mono-num text-[11px] text-zinc-300 whitespace-nowrap">
                        {formatDateTime(row.uploaded_at)}
                      </div>
                    {/if}

                    {#if row.state === 'pending' && row.attempts > 0}
                      <div class="text-[11px] leading-snug text-amber-300/90">
                        {t('recordings.retryScheduledHint')}
                      </div>
                    {/if}

                    {#if row.error}
                      <div
                        class={`max-h-28 w-full max-w-[520px] overflow-y-auto rounded-lg border px-2.5 py-1.5 text-[11px] leading-relaxed break-words whitespace-pre-wrap ${
                          row.state === 'failed'
                            ? 'border-rose-500/25 bg-rose-500/8 text-rose-200/95'
                            : 'border-amber-500/25 bg-amber-500/8 text-amber-200/90'
                        }`}
                      >
                        {row.error}
                      </div>
                    {/if}

                    {#if isAdmin && row.remote_path}
                      <div class="flex min-w-0 items-center gap-1">
                        <Icon name="cloud" size={12} class="shrink-0 text-zinc-500" />
                        <span
                          class="font-mono-num min-w-0 flex-1 truncate text-[11px] text-zinc-400"
                          title={row.remote_path}
                        >
                          {row.remote_path}
                        </span>
                        <CopyButton
                          value={row.remote_path}
                          label={t('recordings.copyRemotePathAria', { filename: row.filename })}
                          compact
                          variant="ghost"
                          class="-my-1"
                        />
                      </div>
                    {/if}

                    {#if rowRetryError}
                      <div
                        role="alert"
                        class="w-full max-w-[520px] text-[11px] leading-relaxed break-words text-rose-300"
                      >
                        {rowRetryError}
                      </div>
                    {/if}
                  </div>
                </td>

                <td class="py-3.5 pr-4 pl-1.5 text-right whitespace-nowrap 2xl:pr-6 2xl:pl-2">
                  {#if row.state === 'failed'}
                    <div class="inline-flex max-w-full flex-col items-end gap-1">
                      <button
                        type="button"
                        onclick={() => void handleRetry(row)}
                        disabled={!cloudEnabled || retrying}
                        aria-label={t('recordings.retryAria', { filename: row.filename })}
                        title={!cloudEnabled ? t('recordings.retryDisabledCloudOff') : undefined}
                        class="inline-flex min-h-[32px] cursor-pointer items-center gap-1.5 rounded-lg border border-amber-400/30 bg-amber-500/12 px-2 text-xs font-medium whitespace-nowrap text-amber-200 transition-colors hover:bg-amber-500/22 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-amber-400 disabled:cursor-not-allowed disabled:border-white/10 disabled:bg-zinc-800/70 disabled:text-zinc-500"
                      >
                        <Icon name={retrying ? 'spinner' : 'refresh'} size={13} />
                        <span>{retrying ? t('recordings.retryingBtn') : t('recordings.retryBtn')}</span>
                      </button>
                      {#if !cloudEnabled && serverInfo !== null}
                        <span class="max-w-full text-right text-[10px] leading-tight whitespace-normal text-zinc-500">
                          {t('recordings.retryDisabledCloudOff')}
                        </span>
                      {/if}
                    </div>
                  {:else}
                    <span class="text-xs text-zinc-500">—</span>
                  {/if}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>

      <!-- Mobile / Tablet / Narrow-desktop cards -->
      <div class="divide-y divide-white/8 xl:hidden">
        {#each recordings as row (row.id)}
          {const meta = $derived(badgeMeta(row))}
          {const range = $derived(formatTimeRange(row.started_at, row.ended_at))}
          {const retrying = $derived(Boolean(retryingIds[row.id]))}
          {const rowRetryError = $derived(retryErrors[row.id])}
          <div class="space-y-3 p-4">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <StatusBadge
                label={meta.label}
                description={meta.description}
                dotClass={meta.dotClass}
                badgeClass={meta.badgeClass}
                pulse={meta.pulse}
              />
              <span class="font-mono-num text-xs text-zinc-300">
                {formatBytes(row.size_bytes)}
              </span>
            </div>

            <div class="font-mono-num break-all text-xs font-medium text-zinc-100" title={row.filename}>
              {row.filename}
            </div>

            <div class="grid grid-cols-1 gap-y-2 rounded-xl border border-white/6 bg-zinc-950/55 px-3 py-2.5 text-[11px] sm:grid-cols-2 sm:gap-x-4">
              <div class="min-w-0">
                <span class="text-zinc-500">{t('recordings.colStreamKey')}</span>
                <div class="mt-0.5 flex flex-wrap items-center gap-1.5 text-zinc-200">
                  {#if row.stream_key_title}
                    <span class="break-words font-medium">{row.stream_key_title}</span>
                  {/if}
                  {#if row.app_name}
                    <span class="font-mono-num rounded bg-zinc-800/90 px-1.5 py-0.5 text-[10px] text-zinc-300">
                      {row.app_name}
                    </span>
                  {/if}
                  {#if !row.stream_key_title && !row.app_name}
                    <span class="text-zinc-500">—</span>
                  {/if}
                </div>
              </div>

              {#if isAdmin}
                <div class="min-w-0">
                  <span class="text-zinc-500">{t('recordings.colUsername')}</span>
                  <div class="mt-0.5 truncate text-zinc-200">{row.username || '—'}</div>
                </div>
              {/if}

              <div class="min-w-0">
                <span class="text-zinc-500">{t('recordings.colTimeRange')}</span>
                <div class="font-mono-num mt-0.5 text-zinc-300">
                  <div>{range.start}</div>
                  {#if range.end}
                    <div class="text-zinc-500">→ {range.end}</div>
                  {/if}
                </div>
              </div>

              <div class="min-w-0">
                <span class="text-zinc-500">{t('recordings.colUploadedAt')}</span>
                <div class="mt-0.5 text-zinc-300">
                  <div class="font-mono-num">{row.uploaded_at ? formatDateTime(row.uploaded_at) : '—'}</div>
                  {#if row.local_deleted}
                    <div class="text-zinc-500">{t('recordings.localDeletedHint')}</div>
                  {:else if row.state === 'uploaded'}
                    <div class="text-zinc-400">{t('recordings.localKeptHint')}</div>
                  {/if}
                </div>
              </div>

              <div class="min-w-0">
                <span class="text-zinc-500">{t('recordings.colAttemptsError')}</span>
                <div class="font-mono-num mt-0.5 text-zinc-200">{formatAttempts(row)}</div>
              </div>

              {#if isAdmin && row.remote_path}
                <div class="min-w-0 sm:col-span-2">
                  <span class="text-zinc-500">{t('recordings.colRemotePath')}</span>
                  <div class="mt-0.5 flex min-w-0 items-center gap-1">
                    <span
                      class="font-mono-num min-w-0 flex-1 truncate text-zinc-300"
                      title={row.remote_path}
                    >
                      {row.remote_path}
                    </span>
                    <CopyButton
                      value={row.remote_path}
                      label={t('recordings.copyRemotePathAria', { filename: row.filename })}
                      compact
                      variant="ghost"
                    />
                  </div>
                </div>
              {/if}
            </div>

            {#if row.state === 'pending' && row.attempts > 0}
              <div class="text-[11px] text-amber-300/90">
                {t('recordings.retryScheduledHint')}
              </div>
            {/if}

            {#if row.error}
              <div
                class={`max-h-24 overflow-y-auto rounded-xl border px-3 py-2 font-mono-num text-[11px] leading-relaxed break-words whitespace-pre-wrap ${
                  row.state === 'failed'
                    ? 'border-rose-500/25 bg-rose-500/8 text-rose-200/95'
                    : 'border-amber-500/25 bg-amber-500/8 text-amber-200/90'
                }`}
              >
                {row.error}
              </div>
            {/if}

            {#if rowRetryError}
              <div
                role="alert"
                class="rounded-xl border border-rose-500/30 bg-rose-500/10 px-3 py-2 text-[11px] leading-relaxed break-words text-rose-200"
              >
                {rowRetryError}
              </div>
            {/if}

            {#if row.state === 'failed'}
              <div class="flex flex-wrap items-center justify-between gap-2 pt-0.5">
                {#if !cloudEnabled && serverInfo !== null}
                  <span class="text-[11px] text-zinc-500">
                    {t('recordings.retryDisabledCloudOff')}
                  </span>
                {:else}
                  <span></span>
                {/if}
                <button
                  type="button"
                  onclick={() => void handleRetry(row)}
                  disabled={!cloudEnabled || retrying}
                  aria-label={t('recordings.retryAria', { filename: row.filename })}
                  class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-amber-400/30 bg-amber-500/12 px-4 text-xs font-medium text-amber-200 transition-colors hover:bg-amber-500/22 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-amber-400 disabled:cursor-not-allowed disabled:border-white/10 disabled:bg-zinc-800/70 disabled:text-zinc-500"
                >
                  <Icon name={retrying ? 'spinner' : 'refresh'} size={14} />
                  <span>{retrying ? t('recordings.retryingBtn') : t('recordings.retryBtn')}</span>
                </button>
              </div>
            {/if}
          </div>
        {/each}
      </div>
    {/if}

    <!-- Pagination -->
    <nav
      aria-label={t('recordings.paginationAria')}
      class="flex flex-wrap items-center justify-between gap-3 border-t border-white/8 bg-zinc-950/35 px-4 py-3 sm:px-6"
    >
      <span class="font-mono-num text-xs text-zinc-300">
        {total === 0 || recordings.length === 0
          ? t('recordings.paginationEmpty')
          : t('recordings.paginationRange', {
              start: rangeStart,
              end: rangeEnd,
              total
            })}
      </span>

      <div class="flex items-center gap-2">
        <button
          type="button"
          onclick={handlePrevPage}
          disabled={!canPrev}
          class="inline-flex min-h-[34px] cursor-pointer items-center gap-1 rounded-lg border border-white/10 bg-zinc-900/80 px-3 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-40 max-sm:min-h-[38px]"
        >
          <Icon name="chevron-left" size={14} />
          <span>{t('recordings.prevPage')}</span>
        </button>

        <button
          type="button"
          onclick={handleNextPage}
          disabled={!canNext}
          class="inline-flex min-h-[34px] cursor-pointer items-center gap-1 rounded-lg border border-white/10 bg-zinc-900/80 px-3 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-40 max-sm:min-h-[38px]"
        >
          <span>{t('recordings.nextPage')}</span>
          <Icon name="chevron-right" size={14} />
        </button>
      </div>
    </nav>
  </Card>
</div>
