<script lang="ts">
  import { onMount } from 'svelte';
  import { api, ApiError } from '../lib/api';
  import Card from '../lib/components/Card.svelte';
  import ConfirmDialog from '../lib/components/ConfirmDialog.svelte';
  import Icon from '../lib/components/Icon.svelte';
  import Modal from '../lib/components/Modal.svelte';
  import Toggle from '../lib/components/Toggle.svelte';
  import { formatDateTime, validateWebhookUrl } from '../lib/format';
  import { t, type MessageKey } from '../lib/i18n/index.svelte';
  import { toast } from '../lib/stores/toast.svelte';
  import {
    WEBHOOK_EVENTS,
    WEBHOOK_KINDS,
    getWebhookEventMeta,
    getWebhookKindLabel,
    type CreateWebhookInput,
    type UpdateWebhookInput,
    type Webhook,
    type WebhookEvent,
    type WebhookKind
  } from '../lib/types';

  type FormError =
    | { kind: 'i18n'; key: MessageKey; params?: Record<string, string | number> }
    | { kind: 'raw'; message: string };

  let webhooks = $state<Webhook[]>([]);
  let loading = $state(true);
  let loadError = $state<string | null>(null);
  let togglePendingIds = $state<Record<number, boolean>>({});
  let testingIds = $state<Record<number, boolean>>({});

  // Create / Edit Modal
  let modalOpen = $state(false);
  let editingWebhook = $state<Webhook | null>(null);
  let formName = $state('');
  let formKind = $state<WebhookKind>('generic');
  let formUrl = $state('');
  let formSecret = $state('');
  let formShowSecret = $state(false);
  let formClearSecret = $state(false);
  let formBotToken = $state('');
  let formShowBotToken = $state(false);
  let formChatId = $state('');
  let formEvents = $state<WebhookEvent[]>([...WEBHOOK_EVENTS]);
  let formEnabled = $state(true);
  let formError = $state<FormError | null>(null);
  let submitting = $state(false);

  // Delete confirm
  let deleteTarget = $state<Webhook | null>(null);
  let deleting = $state(false);

  const formErrorMessage = $derived.by(() => {
    if (!formError) return null;
    return formError.kind === 'i18n' ? t(formError.key, formError.params) : formError.message;
  });

  function kindBadgeClass(kind: WebhookKind): string {
    switch (kind) {
      case 'discord':
        return 'border-indigo-500/30 bg-indigo-500/12 text-indigo-300';
      case 'telegram':
        return 'border-sky-500/30 bg-sky-500/12 text-sky-300';
      default:
        return 'border-white/12 bg-zinc-800/80 text-zinc-200';
    }
  }

  function webhookEvents(w: Webhook): WebhookEvent[] {
    return Array.isArray(w.events) ? w.events : [];
  }

  async function loadWebhooks() {
    if (webhooks.length === 0) loading = true;
    loadError = null;
    try {
      const list = await api.listWebhooks();
      webhooks = Array.isArray(list) ? list : [];
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) return;
      loadError = err instanceof Error ? err.message : t('alerts.errLoad');
    } finally {
      loading = false;
    }
  }

  onMount(() => {
    loadWebhooks();
  });

  function openCreateModal() {
    editingWebhook = null;
    formName = '';
    formKind = 'generic';
    formUrl = '';
    formSecret = '';
    formShowSecret = false;
    formClearSecret = false;
    formBotToken = '';
    formShowBotToken = false;
    formChatId = '';
    formEvents = [...WEBHOOK_EVENTS];
    formEnabled = true;
    formError = null;
    modalOpen = true;
  }

  function openEditModal(w: Webhook) {
    editingWebhook = w;
    formName = w.name;
    formKind = w.kind;
    formUrl = '';
    formSecret = '';
    formShowSecret = false;
    formClearSecret = false;
    formBotToken = '';
    formShowBotToken = false;
    formChatId = w.chat_id ?? '';
    formEvents = [...webhookEvents(w)];
    formEnabled = w.is_enabled;
    formError = null;
    modalOpen = true;
  }

  function selectKind(nextKind: WebhookKind) {
    if (editingWebhook) return;
    formKind = nextKind;
    formError = null;
  }

  function toggleEvent(eventName: WebhookEvent) {
    if (formEvents.includes(eventName)) {
      formEvents = formEvents.filter((e) => e !== eventName);
    } else {
      formEvents = WEBHOOK_EVENTS.filter((e) => e === eventName || formEvents.includes(e));
    }
  }

  function validateForm(): FormError | null {
    const trimmedName = formName.trim();
    if (!trimmedName) {
      return { kind: 'i18n', key: 'validation.webhookNameRequired' };
    }
    if (trimmedName.length > 64) {
      return { kind: 'i18n', key: 'validation.webhookNameLength' };
    }

    if (formKind === 'generic' || formKind === 'discord') {
      const trimmedUrl = formUrl.trim();
      if (!editingWebhook || trimmedUrl !== '') {
        if (!trimmedUrl) {
          return { kind: 'i18n', key: 'validation.webhookUrlRequired' };
        }
        if (!/^https?:\/\//i.test(trimmedUrl)) {
          return { kind: 'i18n', key: 'validation.webhookUrlProtocol' };
        }
        if (validateWebhookUrl(trimmedUrl) !== null) {
          return { kind: 'i18n', key: 'validation.webhookUrlInvalid' };
        }
      }
    } else if (formKind === 'telegram') {
      if (!editingWebhook && !formBotToken.trim()) {
        return { kind: 'i18n', key: 'validation.telegramBotTokenRequired' };
      }
      if (!formChatId.trim()) {
        return { kind: 'i18n', key: 'validation.telegramChatIdRequired' };
      }
    }

    return null;
  }

  async function submitForm(event: SubmitEvent) {
    event.preventDefault();
    formError = null;

    const validationErr = validateForm();
    if (validationErr) {
      formError = validationErr;
      return;
    }

    const trimmedName = formName.trim();
    const orderedEvents = WEBHOOK_EVENTS.filter((e) => formEvents.includes(e));
    submitting = true;

    try {
      if (editingWebhook) {
        const payload: UpdateWebhookInput = {
          name: trimmedName,
          events: orderedEvents,
          is_enabled: formEnabled
        };

        if (editingWebhook.kind === 'generic') {
          if (formUrl.trim()) payload.url = formUrl.trim();
          if (editingWebhook.has_secret && formClearSecret) {
            payload.clear_secret = true;
          } else if (formSecret.trim()) {
            payload.secret = formSecret.trim();
          }
        } else if (editingWebhook.kind === 'discord') {
          if (formUrl.trim()) payload.url = formUrl.trim();
        } else if (editingWebhook.kind === 'telegram') {
          if (formBotToken.trim()) payload.bot_token = formBotToken.trim();
          payload.chat_id = formChatId.trim();
        }

        const updated = await api.updateWebhook(editingWebhook.id, payload);
        modalOpen = false;
        editingWebhook = null;
        toast.success(t('alerts.toastUpdated', { name: updated.name }));
        await loadWebhooks();
      } else {
        const payload: CreateWebhookInput = {
          name: trimmedName,
          kind: formKind,
          events: orderedEvents,
          is_enabled: formEnabled
        };

        if (formKind === 'generic') {
          payload.url = formUrl.trim();
          if (formSecret.trim()) payload.secret = formSecret.trim();
        } else if (formKind === 'discord') {
          payload.url = formUrl.trim();
        } else if (formKind === 'telegram') {
          payload.bot_token = formBotToken.trim();
          payload.chat_id = formChatId.trim();
        }

        const created = await api.createWebhook(payload);
        modalOpen = false;
        toast.success(t('alerts.toastCreated', { name: created.name }));
        await loadWebhooks();
      }
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) return;
      if (err instanceof Error && err.message) {
        formError = { kind: 'raw', message: err.message };
      } else {
        formError = { kind: 'i18n', key: 'alerts.errSave' };
      }
    } finally {
      submitting = false;
    }
  }

  async function handleToggleEnabled(w: Webhook, nextEnabled: boolean) {
    togglePendingIds = { ...togglePendingIds, [w.id]: true };
    try {
      const updated = await api.updateWebhook(w.id, { is_enabled: nextEnabled });
      webhooks = webhooks.map((item) => (item.id === updated.id ? updated : item));
      toast.success(
        updated.is_enabled
          ? t('alerts.toastEnabled', { name: updated.name })
          : t('alerts.toastDisabled', { name: updated.name })
      );
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) return;
      toast.error(err instanceof Error ? err.message : t('alerts.errToggle'));
    } finally {
      const next = { ...togglePendingIds };
      delete next[w.id];
      togglePendingIds = next;
    }
  }

  async function handleTestWebhook(w: Webhook) {
    testingIds = { ...testingIds, [w.id]: true };
    try {
      await api.testWebhook(w.id);
      toast.success(t('alerts.toastTestSent'));
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) return;
      toast.error(err instanceof Error ? err.message : t('alerts.toastTestFailed'));
    } finally {
      const next = { ...testingIds };
      delete next[w.id];
      testingIds = next;
    }
  }

  async function confirmDelete() {
    if (!deleteTarget) return;
    const target = deleteTarget;
    deleting = true;
    try {
      await api.deleteWebhook(target.id);
      webhooks = webhooks.filter((item) => item.id !== target.id);
      toast.success(t('alerts.toastDeleted', { name: target.name }));
      deleteTarget = null;
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) return;
      toast.error(err instanceof Error ? err.message : t('alerts.errDelete'));
    } finally {
      deleting = false;
    }
  }
</script>

<div class="space-y-6">
  <!-- Header -->
  <div class="flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between">
    <div class="min-w-0">
      <h1 class="text-2xl font-semibold tracking-tight text-zinc-50">{t('alerts.title')}</h1>
      <p class="mt-1 text-sm text-zinc-400">
        {t('alerts.subtitle')}
      </p>
    </div>

    <div class="flex w-full items-center gap-2 sm:w-auto sm:shrink-0">
      <button
        type="button"
        onclick={loadWebhooks}
        disabled={loading}
        class="inline-flex min-h-[40px] shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900/80 px-3.5 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50"
      >
        <Icon name={loading ? 'spinner' : 'refresh'} size={14} />
        <span>{t('common.refresh')}</span>
      </button>
      <button
        type="button"
        onclick={openCreateModal}
        class="inline-flex min-h-[40px] flex-1 cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold whitespace-nowrap text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 sm:flex-none"
      >
        <Icon name="plus" size={16} />
        <span>{t('alerts.addWebhook')}</span>
      </button>
    </div>
  </div>

  <!-- Error -->
  {#if loadError}
    <div
      role="alert"
      class="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-rose-500/30 bg-rose-500/10 px-5 py-4 text-sm text-rose-200"
    >
      <div class="flex min-w-0 items-center gap-2.5">
        <Icon name="alert" size={18} class="shrink-0 text-rose-400" />
        <span class="min-w-0 break-words">{loadError}</span>
      </div>
      <button
        type="button"
        onclick={loadWebhooks}
        class="inline-flex min-h-[36px] shrink-0 cursor-pointer items-center gap-1.5 rounded-xl border border-rose-400/30 bg-rose-500/15 px-3 text-xs font-medium text-rose-100 transition-colors hover:bg-rose-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400"
      >
        <Icon name="refresh" size={14} />
        <span>{t('common.retry')}</span>
      </button>
    </div>
  {/if}

  <!-- Content -->
  {#if loading && webhooks.length === 0}
    <div class="grid grid-cols-1 gap-4 lg:grid-cols-2">
      {#each [1, 2] as n (n)}
        <Card padding="p-5">
          <div class="space-y-4">
            <div class="flex items-center justify-between gap-3">
              <div class="h-5 w-44 animate-pulse rounded bg-zinc-800"></div>
              <div class="h-5 w-10 animate-pulse rounded-full bg-zinc-800"></div>
            </div>
            <div class="h-12 animate-pulse rounded-xl bg-zinc-900"></div>
            <div class="flex flex-wrap gap-1.5">
              <div class="h-6 w-24 animate-pulse rounded-md bg-zinc-900"></div>
              <div class="h-6 w-20 animate-pulse rounded-md bg-zinc-900"></div>
              <div class="h-6 w-24 animate-pulse rounded-md bg-zinc-900"></div>
            </div>
          </div>
        </Card>
      {/each}
    </div>
  {:else if webhooks.length === 0 && !loadError}
    <Card padding="p-10 sm:p-14">
      <div class="flex flex-col items-center justify-center text-center">
        <div
          class="mb-4 flex h-14 w-14 items-center justify-center rounded-2xl border border-white/10 bg-zinc-900 text-zinc-400"
        >
          <Icon name="bell" size={26} />
        </div>
        <h2 class="text-base font-semibold text-zinc-100">{t('alerts.emptyTitle')}</h2>
        <p class="mt-2 max-w-md text-sm leading-relaxed text-zinc-400">
          {t('alerts.emptyDesc')}
        </p>
        <button
          type="button"
          onclick={openCreateModal}
          class="mt-6 inline-flex min-h-[42px] cursor-pointer items-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400"
        >
          <Icon name="plus" size={16} />
          <span>{t('alerts.addWebhook')}</span>
        </button>
      </div>
    </Card>
  {:else if webhooks.length > 0}
    <section aria-label={t('alerts.listTitle')} class="space-y-3">
      <div class="flex items-center justify-between gap-2 px-1">
        <div class="flex items-center gap-2">
          <Icon name="bell" size={16} class="text-emerald-400" />
          <h2 class="text-sm font-semibold text-zinc-100">{t('alerts.listTitle')}</h2>
        </div>
        <span class="font-mono-num rounded-full border border-white/10 bg-zinc-900 px-2.5 py-0.5 text-xs text-zinc-300">
          {webhooks.length}
        </span>
      </div>

      <div class="grid grid-cols-1 gap-4 lg:grid-cols-2">
        {#each webhooks as webhook (webhook.id)}
          {const toggling = $derived(Boolean(togglePendingIds[webhook.id]))}
          {const testing = $derived(Boolean(testingIds[webhook.id]))}
          {const events = $derived(webhookEvents(webhook))}
          <Card
            padding="p-5"
            class={`flex min-w-0 flex-col gap-4 transition-opacity ${
              webhook.is_enabled ? '' : 'opacity-65 hover:opacity-90'
            }`}
          >
            <!-- Top Row -->
            <div class="flex items-start justify-between gap-3">
              <div class="min-w-0 flex-1 space-y-1.5">
                <div class="flex flex-wrap items-center gap-2">
                  <h3 class="truncate text-base font-semibold tracking-tight text-zinc-50" title={webhook.name}>
                    {webhook.name}
                  </h3>
                  <span
                    class={`inline-flex shrink-0 items-center rounded-full border px-2.5 py-0.5 text-[11px] font-medium whitespace-nowrap ${kindBadgeClass(webhook.kind)}`}
                  >
                    {getWebhookKindLabel(webhook.kind)}
                  </span>
                  {#if webhook.kind === 'generic' && webhook.has_secret}
                    <span
                      title={webhook.secret
                        ? t('alerts.signedTooltip', { secret: webhook.secret })
                        : t('alerts.signedTooltipFallback')}
                      class="inline-flex shrink-0 items-center gap-1 rounded-md border border-emerald-500/25 bg-emerald-500/10 px-1.5 py-0.5 text-[10px] font-medium whitespace-nowrap text-emerald-300"
                    >
                      <Icon name="shield" size={11} />
                      <span>{t('alerts.signedBadge')}</span>
                    </span>
                  {/if}
                </div>
                <p class="font-mono-num text-[11px] text-zinc-500">
                  {formatDateTime(webhook.updated_at || webhook.created_at)}
                </p>
              </div>

              <div class="flex shrink-0 items-center gap-2 pt-0.5">
                <Toggle
                  size="sm"
                  checked={webhook.is_enabled}
                  loading={toggling}
                  label={t('alerts.toggleAria', { name: webhook.name })}
                  onchange={(next) => handleToggleEnabled(webhook, next)}
                />
                <span
                  class={`hidden text-xs whitespace-nowrap sm:inline ${
                    webhook.is_enabled ? 'text-emerald-300' : 'text-zinc-400'
                  }`}
                >
                  {webhook.is_enabled ? t('common.enabled') : t('common.disabled')}
                </span>
              </div>
            </div>

            <!-- Destination (Masked) -->
            <div class="space-y-2 rounded-xl border border-white/8 bg-zinc-950/60 px-3.5 py-2.5 text-xs">
              {#if webhook.kind === 'telegram'}
                <div class="flex flex-col gap-0.5 sm:flex-row sm:items-center sm:gap-2">
                  <span class="shrink-0 text-[11px] font-medium text-zinc-400 sm:w-20">
                    {t('alerts.botTokenLabel')}
                  </span>
                  <code class="font-mono-num min-w-0 flex-1 break-all text-zinc-200">
                    {webhook.bot_token || t('common.notSetYet')}
                  </code>
                </div>
                <div class="flex flex-col gap-0.5 border-t border-white/6 pt-2 sm:flex-row sm:items-center sm:gap-2">
                  <span class="shrink-0 text-[11px] font-medium text-zinc-400 sm:w-20">
                    {t('alerts.chatIdLabel')}
                  </span>
                  <code class="font-mono-num min-w-0 flex-1 break-all text-zinc-200">
                    {webhook.chat_id || t('common.notSetYet')}
                  </code>
                </div>
              {:else}
                <div class="flex flex-col gap-0.5 sm:flex-row sm:items-center sm:gap-2">
                  <span class="shrink-0 text-[11px] font-medium text-zinc-400">
                    {t('alerts.urlLabel')}
                  </span>
                  <code class="font-mono-num min-w-0 flex-1 break-all text-zinc-200">
                    {webhook.url || t('common.notSetYet')}
                  </code>
                </div>
              {/if}
            </div>

            <!-- Events Chips -->
            <div class="space-y-1.5">
              <div class="text-[11px] font-medium text-zinc-400">{t('alerts.eventsLabel')}</div>
              {#if events.length === 0}
                <div
                  class="inline-flex items-center gap-1.5 rounded-lg border border-dashed border-white/12 bg-zinc-950/40 px-2.5 py-1 text-xs text-zinc-400"
                >
                  <Icon name="info" size={12} class="shrink-0 text-zinc-500" />
                  <span>{t('alerts.noEvents')}</span>
                </div>
              {:else}
                <div class="flex flex-wrap gap-1.5">
                  {#each events as ev (ev)}
                    {const meta = $derived(getWebhookEventMeta(ev))}
                    <span
                      title={meta.description || ev}
                      class="inline-flex max-w-full items-center rounded-md border border-white/10 bg-zinc-900/90 px-2 py-0.5 text-[11px] text-zinc-200"
                    >
                      <span class="truncate">{meta.label}</span>
                    </span>
                  {/each}
                </div>
              {/if}
            </div>

            <!-- Footer Actions -->
            <div class="mt-auto flex flex-wrap items-center justify-between gap-2 border-t border-white/6 pt-3">
              <button
                type="button"
                disabled={testing}
                onclick={() => handleTestWebhook(webhook)}
                class="inline-flex min-h-[34px] cursor-pointer items-center justify-center gap-1.5 rounded-lg border border-white/10 bg-zinc-800/90 px-3 text-xs font-medium whitespace-nowrap text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-55 max-sm:min-h-[40px] max-sm:w-full"
              >
                <Icon name={testing ? 'spinner' : 'send'} size={13} />
                <span>{testing ? t('alerts.sendingTest') : t('alerts.sendTest')}</span>
              </button>

              <div class="flex items-center gap-1 max-sm:w-full">
                <button
                  type="button"
                  onclick={() => openEditModal(webhook)}
                  class="inline-flex min-h-[34px] cursor-pointer items-center justify-center gap-1.5 rounded-lg px-2.5 text-xs font-medium whitespace-nowrap text-zinc-300 transition-colors hover:bg-white/8 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:min-h-[40px] max-sm:flex-1 max-sm:border max-sm:border-white/10 max-sm:bg-zinc-900"
                >
                  <Icon name="edit" size={13} />
                  <span>{t('common.edit')}</span>
                </button>
                <button
                  type="button"
                  onclick={() => (deleteTarget = webhook)}
                  class="inline-flex min-h-[34px] cursor-pointer items-center justify-center gap-1.5 rounded-lg px-2.5 text-xs font-medium whitespace-nowrap text-rose-300 transition-colors hover:bg-rose-500/12 hover:text-rose-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400/70 max-sm:min-h-[40px] max-sm:flex-1 max-sm:border max-sm:border-rose-500/25 max-sm:bg-rose-500/10"
                >
                  <Icon name="trash" size={13} />
                  <span>{t('common.delete')}</span>
                </button>
              </div>
            </div>
          </Card>
        {/each}
      </div>
    </section>
  {/if}
</div>

<!-- Create / Edit Webhook Modal -->
<Modal
  open={modalOpen}
  title={editingWebhook ? t('alerts.modalEditTitle') : t('alerts.modalCreateTitle')}
  description={editingWebhook ? t('alerts.modalEditDesc') : t('alerts.modalCreateDesc')}
  dismissible={!submitting}
  onclose={() => {
    if (!submitting) {
      modalOpen = false;
      editingWebhook = null;
    }
  }}
>
  <form id="webhook-form" onsubmit={submitForm} class="space-y-4" novalidate>
    {#if formErrorMessage}
      <div
        role="alert"
        class="flex items-start gap-2 rounded-xl border border-rose-500/30 bg-rose-500/10 px-3.5 py-2.5 text-xs text-rose-200"
      >
        <Icon name="alert" size={15} class="mt-0.5 shrink-0 text-rose-400" />
        <span class="min-w-0 break-words">{formErrorMessage}</span>
      </div>
    {/if}

    <!-- Name -->
    <div class="space-y-1.5">
      <label for="wh-name" class="block text-sm font-medium text-zinc-200">
        {t('alerts.fieldName')}
      </label>
      <input
        id="wh-name"
        type="text"
        data-autofocus
        maxlength="64"
        autocomplete="off"
        bind:value={formName}
        placeholder={t('alerts.fieldNamePlaceholder')}
        class="block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
      />
    </div>

    <!-- Kind -->
    <div class="space-y-1.5">
      <span class="block text-sm font-medium text-zinc-200">{t('alerts.fieldKind')}</span>
      {#if editingWebhook}
        <div class="flex flex-wrap items-center gap-2 rounded-xl border border-white/10 bg-zinc-900/50 px-3.5 py-2.5">
          <span
            class={`inline-flex items-center rounded-full border px-2.5 py-0.5 text-xs font-medium whitespace-nowrap ${kindBadgeClass(editingWebhook.kind)}`}
          >
            {getWebhookKindLabel(editingWebhook.kind)}
          </span>
          <span class="text-xs text-zinc-400">{t('alerts.kindImmutableHint')}</span>
        </div>
      {:else}
        <div
          role="radiogroup"
          aria-label={t('alerts.fieldKindGroupAria')}
          class="grid grid-cols-3 gap-2"
        >
          {#each WEBHOOK_KINDS as kind (kind)}
            {const selected = $derived(formKind === kind)}
            <button
              type="button"
              role="radio"
              aria-checked={selected}
              onclick={() => selectKind(kind)}
              class={`inline-flex min-h-[40px] cursor-pointer items-center justify-center rounded-xl border px-3 text-sm font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 ${
                selected
                  ? 'border-emerald-500/45 bg-emerald-500/14 text-emerald-200'
                  : 'border-white/10 bg-zinc-900/80 text-zinc-300 hover:border-white/20 hover:bg-zinc-800 hover:text-white'
              }`}
            >
              {getWebhookKindLabel(kind)}
            </button>
          {/each}
        </div>
      {/if}
    </div>

    <!-- Kind-specific fields -->
    {#if formKind === 'generic' || formKind === 'discord'}
      <div class="space-y-1.5">
        <label for="wh-url" class="block text-sm font-medium text-zinc-200">
          {t('alerts.urlLabel')}
        </label>
        <input
          id="wh-url"
          type="url"
          autocomplete="off"
          autocapitalize="none"
          spellcheck="false"
          bind:value={formUrl}
          placeholder={editingWebhook
            ? editingWebhook.url ||
              (formKind === 'discord'
                ? t('alerts.urlPlaceholderDiscord')
                : t('alerts.urlPlaceholderGeneric'))
            : formKind === 'discord'
              ? t('alerts.urlPlaceholderDiscord')
              : t('alerts.urlPlaceholderGeneric')}
          class="font-mono-num block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
        />
        {#if editingWebhook}
          <p class="text-xs text-zinc-400">{t('alerts.keepUnchangedHint')}</p>
        {/if}
      </div>

      {#if formKind === 'generic'}
        <div class="space-y-1.5">
          <label for="wh-secret" class="block text-sm font-medium text-zinc-200">
            {t('alerts.fieldSecret')}<span class="font-normal text-zinc-400">{t('common.optionalSuffix')}</span>
          </label>
          <div class="relative">
            <input
              id="wh-secret"
              type={formShowSecret ? 'text' : 'password'}
              autocomplete="new-password"
              disabled={editingWebhook?.has_secret && formClearSecret}
              bind:value={formSecret}
              placeholder={editingWebhook?.has_secret
                ? editingWebhook.secret || t('alerts.secretMaskedPlaceholder')
                : t('alerts.secretOptionalPlaceholder')}
              class="font-mono-num block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 pr-11 pl-3.5 text-sm text-zinc-100 placeholder:font-sans placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25 disabled:cursor-not-allowed disabled:opacity-50"
            />
            <button
              type="button"
              disabled={editingWebhook?.has_secret && formClearSecret}
              onclick={() => (formShowSecret = !formShowSecret)}
              aria-label={formShowSecret ? t('alerts.hideSecretAria') : t('alerts.showSecretAria')}
              aria-pressed={formShowSecret}
              class="absolute inset-y-0 right-0 flex w-11 cursor-pointer items-center justify-center rounded-r-xl text-zinc-400 transition-colors hover:text-zinc-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/60 disabled:cursor-not-allowed disabled:opacity-40"
            >
              <Icon name={formShowSecret ? 'eye-off' : 'eye'} size={16} />
            </button>
          </div>
          <p class="text-xs text-zinc-400">
            {#if editingWebhook?.has_secret}
              {t('alerts.keepUnchangedHint')} {t('alerts.secretHint')}
            {:else}
              {t('alerts.secretHint')}
            {/if}
          </p>

          {#if editingWebhook?.has_secret}
            <label
              class="mt-2 flex cursor-pointer items-start gap-2.5 rounded-xl border border-white/8 bg-zinc-900/50 px-3.5 py-2.5 transition-colors hover:border-rose-500/30 hover:bg-rose-500/5"
            >
              <input
                type="checkbox"
                bind:checked={formClearSecret}
                class="mt-0.5 h-4 w-4 shrink-0 cursor-pointer accent-rose-500"
              />
              <span class="min-w-0">
                <span class="block text-xs font-medium text-zinc-100">
                  {t('alerts.clearSecretLabel')}
                </span>
                <span class="block text-[11px] text-zinc-400">
                  {t('alerts.clearSecretDesc')}
                </span>
              </span>
            </label>
          {/if}
        </div>
      {/if}
    {:else if formKind === 'telegram'}
      <div class="space-y-1.5">
        <label for="wh-bot-token" class="block text-sm font-medium text-zinc-200">
          {t('alerts.botTokenLabel')}
        </label>
        <div class="relative">
          <input
            id="wh-bot-token"
            type={formShowBotToken ? 'text' : 'password'}
            autocomplete="new-password"
            spellcheck="false"
            bind:value={formBotToken}
            placeholder={editingWebhook?.bot_token
              ? editingWebhook.bot_token
              : t('alerts.botTokenPlaceholder')}
            class="font-mono-num block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 pr-11 pl-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
          />
          <button
            type="button"
            onclick={() => (formShowBotToken = !formShowBotToken)}
            aria-label={formShowBotToken
              ? t('alerts.hideBotTokenAria')
              : t('alerts.showBotTokenAria')}
            aria-pressed={formShowBotToken}
            class="absolute inset-y-0 right-0 flex w-11 cursor-pointer items-center justify-center rounded-r-xl text-zinc-400 transition-colors hover:text-zinc-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/60"
          >
            <Icon name={formShowBotToken ? 'eye-off' : 'eye'} size={16} />
          </button>
        </div>
        {#if editingWebhook}
          <p class="text-xs text-zinc-400">{t('alerts.keepUnchangedHint')}</p>
        {/if}
      </div>

      <div class="space-y-1.5">
        <label for="wh-chat-id" class="block text-sm font-medium text-zinc-200">
          {t('alerts.chatIdLabel')}
        </label>
        <input
          id="wh-chat-id"
          type="text"
          autocomplete="off"
          spellcheck="false"
          bind:value={formChatId}
          placeholder={t('alerts.chatIdPlaceholder')}
          class="font-mono-num block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:font-sans placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
        />
        <p class="text-xs text-zinc-400">{t('alerts.chatIdHint')}</p>
      </div>
    {/if}

    <!-- Event Subscriptions -->
    <div class="space-y-2">
      <div class="flex flex-wrap items-baseline justify-between gap-2">
        <span class="text-sm font-medium text-zinc-200">{t('alerts.eventsLabel')}</span>
        <span class="text-xs text-zinc-400">
          {t('alerts.eventsFieldHint', {
            selected: formEvents.length,
            total: WEBHOOK_EVENTS.length
          })}
        </span>
      </div>

      <div class="divide-y divide-white/6 rounded-xl border border-white/10 bg-zinc-950/55">
        {#each WEBHOOK_EVENTS as eventName (eventName)}
          {const meta = $derived(getWebhookEventMeta(eventName))}
          {const checked = $derived(formEvents.includes(eventName))}
          <label
            class="flex cursor-pointer items-start gap-3 px-3.5 py-2.5 transition-colors hover:bg-white/4"
          >
            <input
              type="checkbox"
              {checked}
              onchange={() => toggleEvent(eventName)}
              class="mt-1 h-4 w-4 shrink-0 cursor-pointer accent-emerald-500"
            />
            <span class="min-w-0 flex-1">
              <span class="block text-sm font-medium text-zinc-100">{meta.label}</span>
              <span class="block text-xs leading-relaxed text-zinc-400">{meta.description}</span>
            </span>
          </label>
        {/each}
      </div>
    </div>

    <!-- Enabled Toggle -->
    <div class="flex items-center justify-between gap-4 rounded-xl border border-white/10 bg-zinc-900/50 px-3.5 py-3">
      <div class="min-w-0">
        <div class="text-sm font-medium text-zinc-100">{t('alerts.enableTitle')}</div>
        <div class="mt-0.5 text-xs text-zinc-400">{t('alerts.enableDesc')}</div>
      </div>
      <Toggle
        checked={formEnabled}
        label={t('alerts.enableAria')}
        onchange={(next) => (formEnabled = next)}
      />
    </div>
  </form>

  {#snippet footer()}
    <button
      type="button"
      disabled={submitting}
      onclick={() => {
        modalOpen = false;
        editingWebhook = null;
      }}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50"
    >
      {t('common.cancel')}
    </button>
    <button
      type="submit"
      form="webhook-form"
      disabled={submitting}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:opacity-60"
    >
      {#if submitting}
        <Icon name="spinner" size={16} />
      {/if}
      <span>{editingWebhook ? t('common.saveChanges') : t('alerts.submitCreate')}</span>
    </button>
  {/snippet}
</Modal>

<!-- Delete Confirm Dialog -->
<ConfirmDialog
  open={deleteTarget !== null}
  title={t('alerts.confirmDeleteTitle')}
  message={deleteTarget ? t('alerts.confirmDeleteMsg', { name: deleteTarget.name }) : ''}
  confirmLabel={t('common.confirmDelete')}
  busy={deleting}
  onconfirm={confirmDelete}
  oncancel={() => {
    if (!deleting) deleteTarget = null;
  }}
/>
