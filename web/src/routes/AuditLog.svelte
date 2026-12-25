<script lang="ts">
  import { onMount } from 'svelte';
  import { api, ApiError } from '../lib/api';
  import Card from '../lib/components/Card.svelte';
  import ConfirmDialog from '../lib/components/ConfirmDialog.svelte';
  import Icon from '../lib/components/Icon.svelte';
  import { formatBytes, formatDateTime } from '../lib/format';
  import { t, tPlural, type MessageKey } from '../lib/i18n/index.svelte';
  import { toast } from '../lib/stores/toast.svelte';
  import {
    AUDIT_ACTIONS,
    AUDIT_TARGET_TYPES,
    type AuditLogEntry,
    type AuditResult,
    type ConfigImportResult,
    type ConfigImportSections
  } from '../lib/types';

  const MAX_IMPORT_BYTES = 1024 * 1024;
  const PAGE_SIZES = [25, 50, 100] as const;

  const SECTION_ROWS: readonly {
    key: keyof ConfigImportSections;
    labelKey: MessageKey;
  }[] = [
    { key: 'users', labelKey: 'audit.config.section.users' },
    { key: 'stream_keys', labelKey: 'audit.config.section.stream_keys' },
    { key: 'relays', labelKey: 'audit.config.section.relays' },
    { key: 'bindings', labelKey: 'audit.config.section.bindings' },
    { key: 'webhooks', labelKey: 'audit.config.section.webhooks' }
  ];

  // Audit Log state
  let entries = $state<AuditLogEntry[]>([]);
  let total = $state(0);
  let limit = $state<number>(50);
  let offset = $state(0);
  let loading = $state(true);
  let loaded = $state(false);
  let loadError = $state<string | null>(null);
  let expandedIds = $state<Record<number, boolean>>({});

  // Draft filter inputs
  let filterQ = $state('');
  let filterActor = $state('');
  let filterAction = $state('');
  let filterTargetType = $state('');
  let filterResult = $state<AuditResult | ''>('');

  // Active applied filters (used for pagination and refresh)
  let activeQ = $state('');
  let activeActor = $state('');
  let activeAction = $state('');
  let activeTargetType = $state('');
  let activeResult = $state<AuditResult | ''>('');

  // Config export/import state
  let exporting = $state(false);
  let fileInputEl = $state<HTMLInputElement | null>(null);
  let selectedFile = $state<File | null>(null);
  let previewing = $state(false);
  let applying = $state(false);
  let importResult = $state<ConfigImportResult | null>(null);
  let previewForFile = $state<File | null>(null);
  let importError = $state<string | null>(null);
  let applyConfirmOpen = $state(false);
  let backupSectionEl = $state<HTMLElement | null>(null);

  let requestSeq = 0;
  let importSeq = 0;
  let destroyed = false;

  const hasActiveFilters = $derived(
    Boolean(activeQ || activeActor || activeAction || activeTargetType || activeResult)
  );
  const rangeStart = $derived(total === 0 || entries.length === 0 ? 0 : offset + 1);
  const rangeEnd = $derived(total === 0 || entries.length === 0 ? 0 : offset + entries.length);
  const canPrev = $derived(offset > 0 && !loading);
  const canNext = $derived(offset + entries.length < total && !loading);
  const selectedFileTooLarge = $derived(
    selectedFile !== null && selectedFile.size > MAX_IMPORT_BYTES
  );
  const canApplyImport = $derived(
    selectedFile !== null &&
      importResult !== null &&
      importResult.dry_run &&
      !importResult.applied &&
      previewForFile === selectedFile &&
      !previewing &&
      !applying
  );

  function targetTypeLabel(type: string): string {
    switch (type) {
      case 'user':
        return t('audit.targetType.user');
      case 'passkey':
        return t('audit.targetType.passkey');
      case 'stream_key':
        return t('audit.targetType.stream_key');
      case 'relay':
        return t('audit.targetType.relay');
      case 'webhook':
        return t('audit.targetType.webhook');
      case 'recording':
        return t('audit.targetType.recording');
      case 'config':
        return t('audit.targetType.config');
      default:
        return type;
    }
  }

  function hasDetailKeys(entry: AuditLogEntry): boolean {
    return Boolean(entry.detail && Object.keys(entry.detail).length > 0);
  }

  function hasExpandableDetail(entry: AuditLogEntry): boolean {
    return hasDetailKeys(entry) || (entry.result === 'failure' && entry.status_code !== undefined);
  }

  function formatPrettyJson(detail: Record<string, unknown>): string {
    try {
      return JSON.stringify(detail, null, 2);
    } catch {
      return String(detail);
    }
  }

  function formatTargetId(targetId: string): string {
    if (!targetId) return '';
    return targetId.startsWith('#') ? targetId : `#${targetId}`;
  }

  function toggleExpanded(id: number) {
    expandedIds = {
      ...expandedIds,
      [id]: !expandedIds[id]
    };
  }

  async function loadLogs(nextOffset = offset, nextLimit = limit) {
    const seq = ++requestSeq;
    loading = true;
    try {
      const query = (pageOffset: number) =>
        api.listAuditLogs({
          limit: nextLimit,
          offset: pageOffset,
          q: activeQ,
          actor: activeActor,
          action: activeAction,
          target_type: activeTargetType,
          result: activeResult
        });
      let res = await query(nextOffset);
      if (destroyed || seq !== requestSeq) return;
      let nextEntries = Array.isArray(res.entries) ? res.entries : [];
      let nextTotal = typeof res.total === 'number' && Number.isFinite(res.total) ? res.total : nextEntries.length;
      const nextPageLimit = typeof res.limit === 'number' && res.limit > 0 ? res.limit : nextLimit;
      let nextPageOffset = typeof res.offset === 'number' && res.offset >= 0 ? res.offset : nextOffset;
      // If retention pruning shrank the result while the admin was on a later
      // page, clamp once to the last non-empty page instead of showing "empty".
      if (nextEntries.length === 0 && nextTotal > 0 && nextPageOffset > 0) {
        const lastOffset = Math.floor((nextTotal - 1) / nextPageLimit) * nextPageLimit;
        if (lastOffset !== nextPageOffset) {
          res = await query(lastOffset);
          if (destroyed || seq !== requestSeq) return;
          nextEntries = Array.isArray(res.entries) ? res.entries : [];
          nextTotal = typeof res.total === 'number' && Number.isFinite(res.total) ? res.total : nextEntries.length;
          nextPageOffset =
            typeof res.offset === 'number' && res.offset >= 0 ? res.offset : lastOffset;
        }
      }
      entries = nextEntries;
      total = nextTotal;
      limit = nextPageLimit;
      offset = nextPageOffset;
      expandedIds = {};
      loaded = true;
      loadError = null;
    } catch (err) {
      if (destroyed || seq !== requestSeq) return;
      if (err instanceof ApiError && err.status === 401) return;
      loadError = err instanceof Error ? err.message : t('audit.errLoad');
    } finally {
      if (!destroyed && seq === requestSeq) {
        loading = false;
      }
    }
  }

  function handleFilterSubmit(event: SubmitEvent) {
    event.preventDefault();
    activeQ = filterQ.trim();
    activeActor = filterActor.trim();
    activeAction = filterAction.trim();
    activeTargetType = filterTargetType;
    activeResult = filterResult;
    void loadLogs(0, limit);
  }

  function handleResetFilters() {
    filterQ = '';
    filterActor = '';
    filterAction = '';
    filterTargetType = '';
    filterResult = '';
    activeQ = '';
    activeActor = '';
    activeAction = '';
    activeTargetType = '';
    activeResult = '';
    void loadLogs(0, limit);
  }

  function handleLimitChange(event: Event) {
    const select = event.currentTarget as HTMLSelectElement;
    const parsed = Number.parseInt(select.value, 10);
    if (!Number.isFinite(parsed) || parsed <= 0) return;
    limit = parsed;
    void loadLogs(0, parsed);
  }

  function handlePrevPage() {
    if (!canPrev) return;
    void loadLogs(Math.max(0, offset - limit), limit);
  }

  function handleNextPage() {
    if (!canNext) return;
    void loadLogs(offset + limit, limit);
  }

  function scrollToBackup() {
    backupSectionEl?.scrollIntoView({ behavior: 'smooth', block: 'start' });
  }

  // Config Export
  async function handleExport() {
    exporting = true;
    try {
      const filename = await api.exportConfig();
      toast.success(t('audit.config.toastExported', { filename }));
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) return;
      toast.error(err instanceof Error ? err.message : t('audit.config.errExport'));
    } finally {
      if (!destroyed) {
        exporting = false;
      }
    }
  }

  // Config Import
  function resetImportState() {
    importSeq += 1;
    previewing = false;
    importResult = null;
    previewForFile = null;
    importError = null;
  }

  function openFilePicker() {
    fileInputEl?.click();
  }

  function handleFileChange(event: Event) {
    const input = event.currentTarget as HTMLInputElement;
    const file = input.files?.[0] ?? null;
    // Allow re-selecting the exact same file path later
    input.value = '';
    if (!file) return;
    selectedFile = file;
    resetImportState();
  }

  function clearSelectedFile() {
    selectedFile = null;
    if (fileInputEl) {
      fileInputEl.value = '';
    }
    resetImportState();
  }

  function mapImportError(err: unknown): string {
    if (err instanceof ApiError) {
      if (err.status === 413) {
        return t('audit.config.errTooLarge');
      }
      if (err.message) return err.message;
    }
    if (err instanceof Error && err.message) return err.message;
    return t('audit.config.errImport');
  }

  async function handlePreviewImport() {
    if (!selectedFile) return;
    const file = selectedFile;
    const seq = ++importSeq;
    previewing = true;
    importError = null;
    importResult = null;
    previewForFile = null;

    try {
      const result = await api.importConfig(file, true);
      if (destroyed || seq !== importSeq || selectedFile !== file) return;
      importResult = result;
      previewForFile = file;
      toast.success(t('audit.config.toastPreviewOk'));
    } catch (err) {
      if (destroyed || seq !== importSeq || selectedFile !== file) return;
      if (err instanceof ApiError && err.status === 401) return;
      const msg = mapImportError(err);
      importError = msg;
      toast.error(msg);
    } finally {
      if (!destroyed && seq === importSeq) {
        previewing = false;
      }
    }
  }

  function requestApplyImport() {
    if (!canApplyImport) return;
    applyConfirmOpen = true;
  }

  async function confirmApplyImport() {
    if (!selectedFile || !canApplyImport) return;
    const file = selectedFile;
    const seq = ++importSeq;
    applying = true;
    importError = null;

    try {
      const result = await api.importConfig(file, false);
      if (destroyed || seq !== importSeq) return;
      importResult = result;
      // Clear preview lock so a second apply requires running a fresh preview
      previewForFile = null;
      applyConfirmOpen = false;
      if (result.applied) {
        toast.success(t('audit.config.toastApplied'));
        void loadLogs(0, limit);
      }
    } catch (err) {
      if (destroyed || seq !== importSeq) return;
      if (err instanceof ApiError && err.status === 401) return;
      applyConfirmOpen = false;
      const msg = mapImportError(err);
      importError = msg;
      toast.error(msg);
    } finally {
      if (!destroyed && seq === importSeq) {
        applying = false;
      }
    }
  }

  onMount(() => {
    void loadLogs(0, limit);
    return () => {
      destroyed = true;
    };
  });
</script>

<div class="space-y-6">
  <!-- Header -->
  <div class="flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between">
    <div class="min-w-0">
      <h1 class="text-2xl font-semibold tracking-tight text-zinc-50">{t('audit.title')}</h1>
      <p class="mt-1 text-sm text-zinc-400">
        {t('audit.subtitle')}
      </p>
    </div>

    <div class="flex flex-wrap items-center gap-2 sm:shrink-0 sm:justify-end">
      <button
        type="button"
        onclick={scrollToBackup}
        class="inline-flex min-h-[38px] shrink-0 cursor-pointer items-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900/80 px-3.5 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:min-h-[40px]"
      >
        <Icon name="download" size={14} />
        <span>{t('audit.jumpToBackup')}</span>
      </button>

      <button
        type="button"
        onclick={() => void loadLogs(offset, limit)}
        disabled={loading}
        class="inline-flex min-h-[38px] shrink-0 cursor-pointer items-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900/80 px-3.5 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50 max-sm:min-h-[40px]"
      >
        <Icon name={loading ? 'spinner' : 'refresh'} size={14} />
        <span>{t('common.refresh')}</span>
      </button>
    </div>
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
          {loadError}{#if loaded}<span class="ml-1.5 text-xs opacity-85">{t('audit.staleSuffix')}</span>{/if}
        </span>
      </div>
      <button
        type="button"
        onclick={() => void loadLogs(offset, limit)}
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

  <!-- Audit Log Table Card -->
  <Card padding="p-0" class="overflow-hidden">
    <!-- Filter Bar -->
    <form
      onsubmit={handleFilterSubmit}
      aria-label={t('audit.filtersAria')}
      class="space-y-3 border-b border-white/8 bg-zinc-950/35 px-4 py-4 sm:px-6"
    >
      <div class="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-12">
        <div class="space-y-1 sm:col-span-2 lg:col-span-4">
          <label for="audit-filter-q" class="block text-[11px] font-medium text-zinc-400">
            {t('audit.filterQueryLabel')}
          </label>
          <div class="relative">
            <Icon
              name="search"
              size={14}
              class="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-zinc-500"
            />
            <input
              id="audit-filter-q"
              type="search"
              bind:value={filterQ}
              placeholder={t('audit.filterQueryPlaceholder')}
              class="block min-h-[38px] w-full rounded-xl border border-white/10 bg-zinc-900/80 pr-3 pl-9 text-xs text-zinc-100 placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25 max-sm:min-h-[42px]"
            />
          </div>
        </div>

        <div class="space-y-1 lg:col-span-2">
          <label for="audit-filter-actor" class="block text-[11px] font-medium text-zinc-400">
            {t('audit.filterActorLabel')}
          </label>
          <input
            id="audit-filter-actor"
            type="text"
            autocomplete="off"
            bind:value={filterActor}
            placeholder={t('audit.filterActorPlaceholder')}
            class="block min-h-[38px] w-full rounded-xl border border-white/10 bg-zinc-900/80 px-3 text-xs text-zinc-100 placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25 max-sm:min-h-[42px]"
          />
        </div>

        <div class="space-y-1 lg:col-span-2">
          <label for="audit-filter-action" class="block text-[11px] font-medium text-zinc-400">
            {t('audit.filterActionLabel')}
          </label>
          <input
            id="audit-filter-action"
            type="text"
            list="audit-action-datalist"
            autocomplete="off"
            spellcheck="false"
            bind:value={filterAction}
            placeholder={t('audit.filterActionPlaceholder')}
            class="font-mono-num block min-h-[38px] w-full rounded-xl border border-white/10 bg-zinc-900/80 px-3 text-xs text-zinc-100 placeholder:font-sans placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25 max-sm:min-h-[42px]"
          />
          <datalist id="audit-action-datalist">
            {#each AUDIT_ACTIONS as act (act)}
              <option value={act}></option>
            {/each}
          </datalist>
        </div>

        <div class="space-y-1 lg:col-span-2">
          <label for="audit-filter-target" class="block text-[11px] font-medium text-zinc-400">
            {t('audit.filterTargetTypeLabel')}
          </label>
          <select
            id="audit-filter-target"
            bind:value={filterTargetType}
            class="block min-h-[38px] w-full rounded-xl border border-white/10 bg-zinc-900/80 px-3 text-xs text-zinc-100 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25 max-sm:min-h-[42px]"
          >
            <option value="">{t('audit.filterTargetAll')}</option>
            {#each AUDIT_TARGET_TYPES as targetType (targetType)}
              <option value={targetType}>{targetTypeLabel(targetType)}</option>
            {/each}
          </select>
        </div>

        <div class="space-y-1 lg:col-span-2">
          <label for="audit-filter-result" class="block text-[11px] font-medium text-zinc-400">
            {t('audit.filterResultLabel')}
          </label>
          <select
            id="audit-filter-result"
            bind:value={filterResult}
            class="block min-h-[38px] w-full rounded-xl border border-white/10 bg-zinc-900/80 px-3 text-xs text-zinc-100 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25 max-sm:min-h-[42px]"
          >
            <option value="">{t('audit.filterResultAll')}</option>
            <option value="success">{t('audit.resultSuccess')}</option>
            <option value="failure">{t('audit.resultFailure')}</option>
          </select>
        </div>
      </div>

      <div class="flex flex-wrap items-center justify-between gap-2 pt-0.5">
        <div class="flex flex-wrap items-center gap-2">
          <button
            type="submit"
            disabled={loading}
            class="inline-flex min-h-[34px] cursor-pointer items-center gap-1.5 rounded-xl bg-emerald-500 px-3.5 text-xs font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:opacity-50 max-sm:min-h-[40px]"
          >
            <Icon name={loading ? 'spinner' : 'search'} size={13} />
            <span>{t('audit.applyFilters')}</span>
          </button>

          <button
            type="button"
            onclick={handleResetFilters}
            disabled={loading && !hasActiveFilters}
            class="inline-flex min-h-[34px] cursor-pointer items-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900/75 px-3 text-xs font-medium text-zinc-300 transition-colors hover:border-white/20 hover:bg-zinc-800 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50 max-sm:min-h-[40px]"
          >
            <Icon name="close" size={13} />
            <span>{t('audit.resetFilters')}</span>
          </button>
        </div>

        <div class="flex items-center gap-2 text-xs text-zinc-400">
          {#if loading && loaded}
            <Icon name="spinner" size={13} class="text-emerald-400" />
          {/if}
          <span class="font-mono-num rounded-full border border-white/10 bg-zinc-900 px-2.5 py-0.5 text-xs text-zinc-300">
            {tPlural(total, 'audit.totalCount_one', 'audit.totalCount_other')}
          </span>
        </div>
      </div>
    </form>

    {#if loading && !loaded}
      <div class="space-y-3 p-5 sm:p-6">
        <div class="mb-2 flex items-center gap-2 text-xs text-zinc-400">
          <Icon name="spinner" size={14} class="text-emerald-400" />
          <span>{t('audit.loading')}</span>
        </div>
        {#each [1, 2, 3, 4, 5] as n (n)}
          <div class="h-11 animate-pulse rounded-xl bg-zinc-900/80"></div>
        {/each}
      </div>
    {:else if entries.length === 0 && !loadError}
      <div class="flex flex-col items-center justify-center px-6 py-14 text-center">
        <div
          class="mb-3.5 flex h-12 w-12 items-center justify-center rounded-2xl border border-white/10 bg-zinc-900 text-zinc-400"
        >
          <Icon name="clipboard-list" size={22} />
        </div>
        <h2 class="text-sm font-semibold text-zinc-100">{t('audit.emptyTitle')}</h2>
        <p class="mt-1.5 max-w-sm text-xs leading-relaxed text-zinc-400">
          {hasActiveFilters ? t('audit.emptyFiltered') : t('audit.emptyAll')}
        </p>
        {#if hasActiveFilters}
          <button
            type="button"
            onclick={handleResetFilters}
            class="mt-4 inline-flex min-h-[36px] cursor-pointer items-center gap-1.5 rounded-xl border border-white/12 bg-zinc-900 px-3.5 text-xs font-medium text-zinc-200 transition-colors hover:border-white/25 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
          >
            <Icon name="close" size={13} />
            <span>{t('audit.resetFilters')}</span>
          </button>
        {/if}
      </div>
    {:else if entries.length > 0}
      <!-- Desktop table -->
      <div class="hidden overflow-x-auto md:block">
        <table class="w-full min-w-[960px] text-left text-sm">
          <thead>
            <tr class="border-b border-white/8 bg-zinc-950/45 text-xs font-medium text-zinc-400">
              <th class="px-5 py-3 sm:px-6 whitespace-nowrap">{t('audit.colTime')}</th>
              <th class="px-3 py-3 whitespace-nowrap">{t('audit.colActor')}</th>
              <th class="px-3 py-3 whitespace-nowrap">{t('audit.colAction')}</th>
              <th class="px-3 py-3">{t('audit.colTarget')}</th>
              <th class="px-3 py-3 whitespace-nowrap">{t('audit.colIp')}</th>
              <th class="px-3 py-3 whitespace-nowrap">{t('audit.colResult')}</th>
              <th class="px-5 py-3 text-right sm:px-6 whitespace-nowrap">{t('audit.colDetail')}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-white/6">
            {#each entries as entry (entry.id)}
              {const expandable = $derived(hasExpandableDetail(entry))}
              {const isExpanded = $derived(Boolean(expandedIds[entry.id]))}
              {const detailId = $derived(`audit-detail-${entry.id}`)}
              <tr class="transition-colors hover:bg-white/4">
                <td class="font-mono-num px-5 py-3 text-xs text-zinc-400 whitespace-nowrap sm:px-6">
                  {formatDateTime(entry.time)}
                </td>

                <td class="max-w-[180px] px-3 py-3">
                  <div class="flex min-w-0 flex-wrap items-center gap-1.5">
                    <span
                      class="truncate text-xs font-medium text-zinc-200"
                      title={entry.actor_username || undefined}
                    >
                      {entry.actor_username || (entry.actor_id > 0 ? `#${entry.actor_id}` : '—')}
                    </span>
                    {#if entry.actor_role === 'admin'}
                      <span
                        class="inline-flex shrink-0 items-center rounded border border-emerald-500/25 bg-emerald-500/10 px-1.5 py-0 text-[10px] font-medium text-emerald-300"
                      >
                        {t('common.role.admin')}
                      </span>
                    {:else if entry.actor_role === 'user'}
                      <span
                        class="inline-flex shrink-0 items-center rounded border border-white/10 bg-zinc-800/80 px-1.5 py-0 text-[10px] font-medium text-zinc-300"
                      >
                        {t('common.role.user')}
                      </span>
                    {/if}
                  </div>
                </td>

                <td class="px-3 py-3 whitespace-nowrap">
                  <code class="font-mono-num rounded border border-white/8 bg-zinc-900/90 px-1.5 py-0.5 text-[11px] text-zinc-200">
                    {entry.action}
                  </code>
                </td>

                <td class="max-w-[280px] px-3 py-3">
                  {#if entry.target_type || entry.target_id || entry.target_name}
                    <div class="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5 text-xs">
                      {#if entry.target_type}
                        <span class="rounded bg-zinc-800/90 px-1.5 py-0.5 font-mono-num text-[10px] text-zinc-300">
                          {entry.target_type}
                        </span>
                      {/if}
                      {#if entry.target_id}
                        <span class="font-mono-num text-[11px] text-zinc-400">
                          {formatTargetId(entry.target_id)}
                        </span>
                      {/if}
                      {#if entry.target_name}
                        <span class="min-w-0 break-all text-zinc-200" title={entry.target_name}>
                          {entry.target_name}
                        </span>
                      {/if}
                    </div>
                  {:else}
                    <span class="text-xs text-zinc-500">—</span>
                  {/if}
                </td>

                <td
                  class="font-mono-num max-w-[160px] truncate px-3 py-3 text-xs text-zinc-400 whitespace-nowrap"
                  title={entry.ip || undefined}
                >
                  {entry.ip || '—'}
                </td>

                <td class="px-3 py-3 whitespace-nowrap">
                  <div class="inline-flex items-center gap-1.5">
                    <span
                      class={`inline-flex items-center rounded-full border px-2 py-0.5 text-[11px] font-medium ${
                        entry.result === 'success'
                          ? 'border-emerald-500/30 bg-emerald-500/12 text-emerald-300'
                          : 'border-rose-500/30 bg-rose-500/12 text-rose-300'
                      }`}
                    >
                      {entry.result === 'success' ? t('audit.resultSuccess') : t('audit.resultFailure')}
                    </span>
                    {#if entry.result === 'failure' && entry.status_code !== undefined}
                      <span class="font-mono-num rounded border border-rose-500/20 bg-rose-500/10 px-1.5 py-0.5 text-[10px] font-semibold text-rose-300">
                        {entry.status_code}
                      </span>
                    {/if}
                  </div>
                </td>

                <td class="px-5 py-3 text-right whitespace-nowrap sm:px-6">
                  {#if expandable}
                    <button
                      type="button"
                      aria-expanded={isExpanded}
                      aria-controls={detailId}
                      aria-label={t('audit.detailExpandAria')}
                      onclick={() => toggleExpanded(entry.id)}
                      class="inline-flex min-h-[28px] cursor-pointer items-center gap-1 rounded-lg border border-white/10 bg-zinc-900/75 px-2.5 text-[11px] font-medium text-zinc-300 transition-colors hover:border-white/20 hover:bg-zinc-800 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
                    >
                      <span>{isExpanded ? t('audit.detailHide') : t('audit.detailView')}</span>
                      <Icon
                        name="chevron-down"
                        size={12}
                        class={`transition-transform ${isExpanded ? 'rotate-180' : ''}`}
                      />
                    </button>
                  {:else}
                    <span class="text-xs text-zinc-500">—</span>
                  {/if}
                </td>
              </tr>

              {#if expandable && isExpanded}
                <tr id={detailId} class="bg-zinc-950/65">
                  <td colspan="7" class="px-5 py-3.5 sm:px-6">
                    <div class="space-y-2 rounded-xl border border-white/8 bg-zinc-900/60 p-3.5">
                      {#if entry.status_code !== undefined}
                        <div class="flex items-center gap-2 text-xs">
                          <span class="text-zinc-400">{t('audit.detailStatusCode')}:</span>
                          <span
                            class={`font-mono-num rounded border px-1.5 py-0.5 text-[11px] font-semibold ${
                              entry.result === 'failure'
                                ? 'border-rose-500/25 bg-rose-500/12 text-rose-300'
                                : 'border-emerald-500/25 bg-emerald-500/10 text-emerald-300'
                            }`}
                          >
                            {entry.status_code}
                          </span>
                        </div>
                      {/if}
                      {#if hasDetailKeys(entry) && entry.detail}
                        <div class="space-y-1">
                          <div class="text-[11px] font-medium text-zinc-400">
                            {t('audit.detailMetadata')}
                          </div>
                          <pre class="font-mono-num max-h-64 overflow-auto rounded-lg border border-white/6 bg-zinc-950/80 p-3 text-[11px] leading-relaxed whitespace-pre-wrap break-all text-zinc-200">{formatPrettyJson(entry.detail)}</pre>
                        </div>
                      {/if}
                    </div>
                  </td>
                </tr>
              {/if}
            {/each}
          </tbody>
        </table>
      </div>

      <!-- Mobile cards -->
      <div class="divide-y divide-white/8 md:hidden">
        {#each entries as entry (entry.id)}
          {const expandable = $derived(hasExpandableDetail(entry))}
          <div class="space-y-2.5 p-4">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="flex flex-wrap items-center gap-1.5">
                <span
                  class={`inline-flex items-center rounded-full border px-2 py-0.5 text-[10px] font-medium ${
                    entry.result === 'success'
                      ? 'border-emerald-500/30 bg-emerald-500/12 text-emerald-300'
                      : 'border-rose-500/30 bg-rose-500/12 text-rose-300'
                  }`}
                >
                  {entry.result === 'success' ? t('audit.resultSuccess') : t('audit.resultFailure')}
                </span>
                {#if entry.result === 'failure' && entry.status_code !== undefined}
                  <span class="font-mono-num rounded border border-rose-500/20 bg-rose-500/10 px-1.5 py-0.5 text-[10px] font-semibold text-rose-300">
                    {entry.status_code}
                  </span>
                {/if}
              </div>
              <span class="font-mono-num text-[11px] text-zinc-400 whitespace-nowrap">
                {formatDateTime(entry.time)}
              </span>
            </div>

            <div>
              <code class="font-mono-num break-all rounded border border-white/8 bg-zinc-900/90 px-1.5 py-0.5 text-xs text-zinc-100">
                {entry.action}
              </code>
            </div>

            <div class="grid grid-cols-1 gap-y-2 rounded-xl border border-white/6 bg-zinc-950/55 px-3 py-2.5 text-[11px]">
              <div class="flex flex-wrap items-center gap-1.5">
                <span class="text-zinc-500">{t('audit.colActor')}</span>
                <span class="font-medium text-zinc-200">
                  {entry.actor_username || (entry.actor_id > 0 ? `#${entry.actor_id}` : '—')}
                </span>
                {#if entry.actor_role === 'admin'}
                  <span class="inline-flex items-center rounded border border-emerald-500/25 bg-emerald-500/10 px-1.5 py-0 text-[10px] font-medium text-emerald-300">
                    {t('common.role.admin')}
                  </span>
                {:else if entry.actor_role === 'user'}
                  <span class="inline-flex items-center rounded border border-white/10 bg-zinc-800/80 px-1.5 py-0 text-[10px] font-medium text-zinc-300">
                    {t('common.role.user')}
                  </span>
                {/if}
              </div>

              <div class="flex flex-wrap items-center gap-1.5">
                <span class="text-zinc-500">{t('audit.colTarget')}</span>
                {#if entry.target_type || entry.target_id || entry.target_name}
                  {#if entry.target_type}
                    <span class="font-mono-num rounded bg-zinc-800/90 px-1.5 py-0.5 text-[10px] text-zinc-300">
                      {entry.target_type}
                    </span>
                  {/if}
                  {#if entry.target_id}
                    <span class="font-mono-num text-zinc-400">{formatTargetId(entry.target_id)}</span>
                  {/if}
                  {#if entry.target_name}
                    <span class="break-all text-zinc-200">{entry.target_name}</span>
                  {/if}
                {:else}
                  <span class="text-zinc-500">—</span>
                {/if}
              </div>

              <div class="break-all">
                <span class="text-zinc-500">{t('audit.colIp')}</span>
                <span class="font-mono-num ml-1.5 text-zinc-400">{entry.ip || '—'}</span>
              </div>
            </div>

            {#if expandable}
              <details class="group rounded-xl border border-white/8 bg-zinc-950/55">
                <summary class="flex cursor-pointer list-none items-center justify-between px-3 py-2 text-[11px] font-medium text-zinc-300">
                  <span>{t('audit.colDetail')}</span>
                  <Icon name="chevron-down" size={13} class="text-zinc-400 transition-transform group-open:rotate-180" />
                </summary>
                <div class="space-y-2 border-t border-white/6 p-3">
                  {#if entry.status_code !== undefined}
                    <div class="flex items-center gap-2 text-[11px]">
                      <span class="text-zinc-400">{t('audit.detailStatusCode')}:</span>
                      <span class="font-mono-num font-semibold text-zinc-200">{entry.status_code}</span>
                    </div>
                  {/if}
                  {#if hasDetailKeys(entry) && entry.detail}
                    <pre class="font-mono-num max-h-56 overflow-auto rounded-lg border border-white/6 bg-zinc-950/90 p-2.5 text-[11px] leading-relaxed whitespace-pre-wrap break-all text-zinc-200">{formatPrettyJson(entry.detail)}</pre>
                  {/if}
                </div>
              </details>
            {/if}
          </div>
        {/each}
      </div>
    {/if}

    <!-- Pagination -->
    <nav
      aria-label={t('audit.paginationAria')}
      class="flex flex-wrap items-center justify-between gap-3 border-t border-white/8 bg-zinc-950/35 px-4 py-3 sm:px-6"
    >
      <div class="flex flex-wrap items-center gap-3 text-xs text-zinc-400">
        <span class="font-mono-num text-zinc-300">
          {total === 0 || entries.length === 0
            ? t('audit.paginationEmpty')
            : t('audit.paginationRange', {
                start: rangeStart,
                end: rangeEnd,
                total
              })}
        </span>

        <label class="inline-flex items-center gap-2">
          <span>{t('audit.filterLimitLabel')}</span>
          <select
            value={String(limit)}
            onchange={handleLimitChange}
            disabled={loading}
            class="min-h-[30px] rounded-lg border border-white/10 bg-zinc-900 px-2 text-xs text-zinc-200 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25 disabled:opacity-50"
          >
            {#each PAGE_SIZES as pageSize (pageSize)}
              <option value={String(pageSize)}>{pageSize}</option>
            {/each}
          </select>
        </label>
      </div>

      <div class="flex items-center gap-2">
        <button
          type="button"
          onclick={handlePrevPage}
          disabled={!canPrev}
          class="inline-flex min-h-[34px] cursor-pointer items-center gap-1 rounded-lg border border-white/10 bg-zinc-900/80 px-3 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-40 max-sm:min-h-[38px]"
        >
          <Icon name="chevron-left" size={14} />
          <span>{t('audit.prevPage')}</span>
        </button>

        <button
          type="button"
          onclick={handleNextPage}
          disabled={!canNext}
          class="inline-flex min-h-[34px] cursor-pointer items-center gap-1 rounded-lg border border-white/10 bg-zinc-900/80 px-3 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-40 max-sm:min-h-[38px]"
        >
          <span>{t('audit.nextPage')}</span>
          <Icon name="chevron-right" size={14} />
        </button>
      </div>
    </nav>
  </Card>

  <!-- Config Export / Import Section -->
  <section bind:this={backupSectionEl} aria-labelledby="config-backup-heading" class="scroll-mt-20">
    <Card padding="p-5 sm:p-6" class="space-y-5">
      <div class="space-y-1">
        <div class="flex items-center gap-2">
          <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-emerald-500/25 bg-emerald-500/10 text-emerald-400">
            <Icon name="server" size={16} />
          </div>
          <h2 id="config-backup-heading" class="text-base font-semibold tracking-tight text-zinc-50 sm:text-lg">
            {t('audit.config.title')}
          </h2>
        </div>
        <p class="text-xs leading-relaxed text-zinc-400 sm:text-sm">
          {t('audit.config.subtitle')}
        </p>
      </div>

      <div class="grid grid-cols-1 gap-5 lg:grid-cols-2">
        <!-- Export Panel -->
        <div class="flex flex-col justify-between gap-4 rounded-xl border border-white/8 bg-zinc-950/50 p-4 sm:p-5">
          <div class="space-y-3">
            <div class="flex items-center gap-2">
              <Icon name="download" size={16} class="text-emerald-400" />
              <h3 class="text-sm font-semibold text-zinc-100">{t('audit.config.exportTitle')}</h3>
            </div>
            <p class="text-xs leading-relaxed text-zinc-400">
              {t('audit.config.exportDesc')}
            </p>
            <div class="flex items-start gap-2 rounded-xl border border-amber-500/25 bg-amber-500/8 px-3 py-2.5 text-xs leading-relaxed text-amber-200">
              <Icon name="info" size={15} class="mt-0.5 shrink-0 text-amber-400" />
              <span>{t('audit.config.secretsNote')}</span>
            </div>
          </div>

          <div>
            <button
              type="button"
              onclick={() => void handleExport()}
              disabled={exporting}
              class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:cursor-not-allowed disabled:opacity-60 max-sm:w-full"
            >
              <Icon name={exporting ? 'spinner' : 'download'} size={16} />
              <span>{exporting ? t('audit.config.exporting') : t('audit.config.exportBtn')}</span>
            </button>
          </div>
        </div>

        <!-- Import Panel -->
        <div class="flex flex-col justify-between gap-4 rounded-xl border border-white/8 bg-zinc-950/50 p-4 sm:p-5">
          <div class="space-y-3">
            <div class="flex items-center gap-2">
              <Icon name="upload" size={16} class="text-sky-400" />
              <h3 class="text-sm font-semibold text-zinc-100">{t('audit.config.importTitle')}</h3>
            </div>
            <p class="text-xs leading-relaxed text-zinc-400">
              {t('audit.config.importDesc')}
            </p>

            <input
              bind:this={fileInputEl}
              type="file"
              accept=".json,application/json"
              onchange={handleFileChange}
              class="hidden"
            />

            <div class="flex flex-wrap items-center gap-2.5">
              <button
                type="button"
                onclick={openFilePicker}
                disabled={previewing || applying}
                class="inline-flex min-h-[38px] shrink-0 cursor-pointer items-center gap-1.5 rounded-xl border border-white/12 bg-zinc-900 px-3.5 text-xs font-medium text-zinc-100 transition-colors hover:border-white/25 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-50"
              >
                <Icon name="upload" size={14} />
                <span>{t('audit.config.chooseFile')}</span>
              </button>

              {#if selectedFile}
                <div class="flex min-w-0 flex-1 items-center justify-between gap-2 rounded-xl border border-white/10 bg-zinc-900/80 px-3 py-1.5 text-xs">
                  <div class="min-w-0">
                    <div class="truncate font-mono-num text-zinc-100" title={selectedFile.name}>
                      {selectedFile.name}
                    </div>
                    <div class="font-mono-num text-[11px] text-zinc-400">
                      {formatBytes(selectedFile.size)}
                    </div>
                  </div>
                  <button
                    type="button"
                    onclick={clearSelectedFile}
                    disabled={previewing || applying}
                    aria-label={t('audit.config.clearFileAria')}
                    class="inline-flex h-7 w-7 shrink-0 cursor-pointer items-center justify-center rounded-lg text-zinc-400 transition-colors hover:bg-white/8 hover:text-zinc-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-40"
                  >
                    <Icon name="close" size={14} />
                  </button>
                </div>
              {:else}
                <span class="text-xs text-zinc-500">{t('audit.config.noFileSelected')}</span>
              {/if}
            </div>

            {#if selectedFileTooLarge}
              <div class="flex items-start gap-2 rounded-xl border border-amber-500/25 bg-amber-500/8 px-3 py-2 text-xs text-amber-200">
                <Icon name="alert" size={14} class="mt-0.5 shrink-0 text-amber-400" />
                <span>{t('audit.config.fileTooLargeHint')}</span>
              </div>
            {/if}

            {#if importError}
              <div
                role="alert"
                class="flex items-start gap-2 rounded-xl border border-rose-500/30 bg-rose-500/10 px-3 py-2.5 text-xs text-rose-200"
              >
                <Icon name="alert" size={15} class="mt-0.5 shrink-0 text-rose-400" />
                <span class="min-w-0 break-words">{importError}</span>
              </div>
            {/if}
          </div>

          <div class="space-y-2">
            <div class="flex flex-wrap items-center gap-2">
              <button
                type="button"
                onclick={() => void handlePreviewImport()}
                disabled={!selectedFile || previewing || applying}
                class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-2 rounded-xl border border-white/15 bg-zinc-800 px-4 text-sm font-medium text-zinc-100 transition-colors hover:border-white/25 hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-45 max-sm:flex-1"
              >
                <Icon name={previewing ? 'spinner' : 'search'} size={15} />
                <span>{previewing ? t('audit.config.previewing') : t('audit.config.previewBtn')}</span>
              </button>

              <button
                type="button"
                onclick={requestApplyImport}
                disabled={!canApplyImport}
                class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-2 rounded-xl bg-amber-600 px-4 text-sm font-semibold text-white transition-colors hover:bg-amber-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-amber-400 disabled:cursor-not-allowed disabled:opacity-45 max-sm:flex-1"
              >
                <Icon name={applying ? 'spinner' : 'check'} size={15} />
                <span>{applying ? t('audit.config.applying') : t('audit.config.applyBtn')}</span>
              </button>
            </div>

            {#if !canApplyImport && !importResult?.applied}
              <p class="text-[11px] text-zinc-500">{t('audit.config.applyHint')}</p>
            {/if}
          </div>
        </div>
      </div>

      <!-- Dry-run / Apply Result -->
      {#if importResult}
        <div
          class={`space-y-4 rounded-xl border p-4 sm:p-5 ${
            importResult.applied
              ? 'border-emerald-500/30 bg-emerald-500/6'
              : 'border-sky-500/25 bg-sky-500/6'
          }`}
        >
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2">
              <Icon
                name={importResult.applied ? 'check' : 'info'}
                size={16}
                class={importResult.applied ? 'text-emerald-400' : 'text-sky-400'}
              />
              <h3
                class={`text-sm font-semibold ${
                  importResult.applied ? 'text-emerald-200' : 'text-sky-200'
                }`}
              >
                {importResult.applied
                  ? t('audit.config.resultAppliedTitle')
                  : t('audit.config.resultPreviewTitle')}
              </h3>
            </div>
            <span class="font-mono-num rounded-full border border-white/12 bg-zinc-900/90 px-2.5 py-0.5 text-[11px] text-zinc-300">
              {t('audit.config.schemaVersion', { version: importResult.schema_version })}
            </span>
          </div>

          <!-- Summary totals -->
          <div class="grid grid-cols-3 gap-3">
            <div class="rounded-xl border border-emerald-500/20 bg-zinc-950/60 px-3.5 py-2.5">
              <div class="text-[11px] text-zinc-400">{t('audit.config.colAdded')}</div>
              <div class="font-mono-num mt-0.5 text-xl font-semibold text-emerald-300">
                {importResult.summary.added}
              </div>
            </div>
            <div class="rounded-xl border border-amber-500/20 bg-zinc-950/60 px-3.5 py-2.5">
              <div class="text-[11px] text-zinc-400">{t('audit.config.colUpdated')}</div>
              <div class="font-mono-num mt-0.5 text-xl font-semibold text-amber-300">
                {importResult.summary.updated}
              </div>
            </div>
            <div class="rounded-xl border border-white/10 bg-zinc-950/60 px-3.5 py-2.5">
              <div class="text-[11px] text-zinc-400">{t('audit.config.colSkipped')}</div>
              <div class="font-mono-num mt-0.5 text-xl font-semibold text-zinc-300">
                {importResult.summary.skipped}
              </div>
            </div>
          </div>

          <!-- Per-section table -->
          <div class="overflow-x-auto rounded-xl border border-white/8 bg-zinc-950/55">
            <table class="w-full min-w-[420px] text-left text-xs">
              <thead>
                <tr class="border-b border-white/8 bg-zinc-950/70 text-[11px] font-medium text-zinc-400">
                  <th class="px-4 py-2.5">{t('audit.config.colSection')}</th>
                  <th class="px-4 py-2.5 text-right">{t('audit.config.colAdded')}</th>
                  <th class="px-4 py-2.5 text-right">{t('audit.config.colUpdated')}</th>
                  <th class="px-4 py-2.5 text-right">{t('audit.config.colSkipped')}</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-white/6">
                {#each SECTION_ROWS as row (row.key)}
                  {const section = $derived(importResult.sections[row.key])}
                  <tr>
                    <td class="px-4 py-2.5 font-medium text-zinc-200">{t(row.labelKey)}</td>
                    <td class={`font-mono-num px-4 py-2.5 text-right ${section.added > 0 ? 'font-semibold text-emerald-300' : 'text-zinc-500'}`}>
                      {section.added}
                    </td>
                    <td class={`font-mono-num px-4 py-2.5 text-right ${section.updated > 0 ? 'font-semibold text-amber-300' : 'text-zinc-500'}`}>
                      {section.updated}
                    </td>
                    <td class="font-mono-num px-4 py-2.5 text-right text-zinc-400">
                      {section.skipped}
                    </td>
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>

          <!-- Warnings -->
          {#if importResult.warnings && importResult.warnings.length > 0}
            <div class="space-y-2 rounded-xl border border-amber-500/30 bg-amber-500/10 p-3.5 text-xs text-amber-200">
              <div class="flex items-center gap-2 font-semibold text-amber-100">
                <Icon name="alert" size={14} class="shrink-0 text-amber-400" />
                <span>{t('audit.config.warningsTitle', { count: importResult.warnings.length })}</span>
              </div>
              <ul class="list-disc space-y-1 pl-5 leading-relaxed">
                {#each importResult.warnings as warning, idx (idx)}
                  <li class="break-words">{warning}</li>
                {/each}
              </ul>
            </div>
          {/if}
        </div>
      {/if}
    </Card>
  </section>
</div>

<ConfirmDialog
  open={applyConfirmOpen}
  title={t('audit.config.confirmApplyTitle')}
  message={t('audit.config.confirmApplyMsg', {
    filename: selectedFile?.name ?? '',
    added: importResult?.summary.added ?? 0,
    updated: importResult?.summary.updated ?? 0,
    skipped: importResult?.summary.skipped ?? 0
  })}
  confirmLabel={t('audit.config.applyBtn')}
  tone="warning"
  busy={applying}
  onconfirm={() => void confirmApplyImport()}
  oncancel={() => {
    if (!applying) applyConfirmOpen = false;
  }}
/>
