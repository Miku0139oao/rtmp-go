<script lang="ts">
  import { onMount } from 'svelte';
  import { api, ApiError } from '../lib/api';
  import Card from '../lib/components/Card.svelte';
  import ConfirmDialog from '../lib/components/ConfirmDialog.svelte';
  import Icon from '../lib/components/Icon.svelte';
  import Modal from '../lib/components/Modal.svelte';
  import { formatDateTime } from '../lib/format';
  import { t } from '../lib/i18n/index.svelte';
  import { toast } from '../lib/stores/toast.svelte';
  import type { Passkey } from '../lib/types';
  import {
    createPasskeyCredential,
    getPasskeyErrorDetail,
    getPasskeyRegisterErrorMessage,
    isPasskeySupported,
    isPlatformAuthenticatorAvailable
  } from '../lib/webauthn';

  const MAX_PASSKEY_NAME_LENGTH = 64;
  const MAX_PASSKEYS = 20;

  let passkeys = $state<Passkey[]>([]);
  let loading = $state(true);
  let error = $state<string | null>(null);
  const passkeySupported = isPasskeySupported();
  let platformAuthAvailable = $state<boolean | null>(null);
  let disposed = false;

  // Register modal
  let registerOpen = $state(false);
  let registerPassword = $state('');
  let registerShowPassword = $state(false);
  let registerName = $state('');
  let registerError = $state<string | null>(null);
  let registerErrorDetail = $state<string | null>(null);
  let registering = $state(false);
  let registerStage = $state<'begin' | 'ceremony' | 'finish'>('begin');

  // Delete confirm
  let deleteTarget = $state<Passkey | null>(null);
  let deleting = $state(false);

  const registerBusyLabel = $derived.by(() => {
    switch (registerStage) {
      case 'begin':
        return t('security.stageBegin');
      case 'ceremony':
        return t('security.stageCeremony');
      case 'finish':
        return t('security.stageFinish');
    }
  });

  function attachmentMeta(attachment: string): { label: string; icon: 'fingerprint' | 'key' } | null {
    if (attachment === 'platform') {
      return { label: t('security.attachPlatform'), icon: 'fingerprint' };
    }
    if (attachment === 'cross-platform') {
      return { label: t('security.attachCrossPlatform'), icon: 'key' };
    }
    return null;
  }

  function syncBadgeMeta(pk: Passkey): { label: string; className: string } {
    if (pk.backup_state) {
      return {
        label: t('security.syncSynced'),
        className: 'border-emerald-500/35 bg-emerald-500/12 text-emerald-300'
      };
    }
    if (pk.backup_eligible) {
      return {
        label: t('security.syncEligible'),
        className: 'border-sky-500/30 bg-sky-500/10 text-sky-300'
      };
    }
    return {
      label: t('security.syncLocal'),
      className: 'border-white/12 bg-zinc-800/80 text-zinc-300'
    };
  }

  async function loadPasskeys() {
    if (passkeys.length === 0) loading = true;
    error = null;
    try {
      const res = await api.listPasskeys();
      passkeys = Array.isArray(res.passkeys) ? res.passkeys : [];
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) return;
      error = err instanceof Error ? err.message : t('security.errLoad');
    } finally {
      loading = false;
    }
  }

  async function refreshPlatformAvailability() {
    const available = await isPlatformAuthenticatorAvailable();
    if (!disposed) {
      platformAuthAvailable = available;
    }
  }

  onMount(() => {
    loadPasskeys();
    void refreshPlatformAvailability();
    return () => {
      disposed = true;
    };
  });

  function openRegisterModal() {
    if (!passkeySupported) return;
    registerPassword = '';
    registerShowPassword = false;
    registerName = '';
    registerError = null;
    registerErrorDetail = null;
    registerStage = 'begin';
    registerOpen = true;
    void refreshPlatformAvailability();
  }

  async function submitRegister(event: SubmitEvent) {
    event.preventDefault();
    if (registering) return;
    registerError = null;
    registerErrorDetail = null;

    if (!passkeySupported) {
      registerError = t('security.errUnsupported');
      return;
    }
    if (!registerPassword) {
      registerError = t('security.errPasswordRequired');
      return;
    }

    const trimmedName = registerName.trim();
    if (trimmedName.length > MAX_PASSKEY_NAME_LENGTH) {
      registerError = t('security.errNameTooLong', { max: MAX_PASSKEY_NAME_LENGTH });
      return;
    }

    registering = true;
    registerStage = 'begin';
    let stage: 'begin' | 'ceremony' | 'finish' = 'begin';
    try {
      const beginRes = await api.passkeyRegisterBegin(registerPassword);

      stage = 'ceremony';
      registerStage = 'ceremony';
      const credential = await createPasskeyCredential(beginRes.publicKey);

      stage = 'finish';
      registerStage = 'finish';
      const res = await api.passkeyRegisterFinish(
        beginRes.session_id,
        trimmedName || undefined,
        credential
      );

      passkeys = [...passkeys, res.passkey];
      registerOpen = false;
      registerPassword = '';
      registerName = '';
      toast.success(t('security.toastAdded', { name: res.passkey.name }));
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) return;
      registerError = getPasskeyRegisterErrorMessage(err, stage, platformAuthAvailable !== false);
      registerErrorDetail = getPasskeyErrorDetail(err);
    } finally {
      registering = false;
    }
  }

  async function confirmDelete() {
    if (!deleteTarget) return;
    const target = deleteTarget;
    deleting = true;
    try {
      await api.deletePasskey(target.id);
      passkeys = passkeys.filter((item) => item.id !== target.id);
      toast.success(t('security.toastDeleted', { name: target.name }));
      deleteTarget = null;
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) return;
      toast.error(err instanceof Error ? err.message : t('security.errDelete'));
    } finally {
      deleting = false;
    }
  }
</script>

<div class="space-y-6">
  <!-- Header -->
  <div class="flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between">
    <div>
      <h1 class="text-2xl font-semibold tracking-tight text-zinc-50">{t('security.title')}</h1>
      <p class="mt-1 text-sm text-zinc-400">
        {t('security.subtitle')}
      </p>
    </div>

    <div class="flex w-full items-center gap-2 sm:w-auto sm:shrink-0">
      <button
        type="button"
        onclick={loadPasskeys}
        disabled={loading}
        class="inline-flex min-h-[40px] shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900/80 px-3.5 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50"
      >
        <Icon name={loading ? 'spinner' : 'refresh'} size={14} />
        <span>{t('common.refresh')}</span>
      </button>
      <button
        type="button"
        onclick={openRegisterModal}
        disabled={!passkeySupported}
        title={passkeySupported ? t('security.addPasskey') : t('security.addPasskeyUnsupportedTitle')}
        class="inline-flex min-h-[40px] flex-1 cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold whitespace-nowrap text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:cursor-not-allowed disabled:opacity-50 sm:flex-none"
      >
        <Icon name="plus" size={16} />
        <span>{t('security.addPasskey')}</span>
      </button>
    </div>
  </div>

  <!-- Unsupported Browser Notice -->
  {#if !passkeySupported}
    <div
      role="status"
      class="flex items-start gap-2.5 rounded-2xl border border-amber-500/30 bg-amber-500/10 px-5 py-4 text-sm text-amber-200"
    >
      <Icon name="info" size={18} class="mt-0.5 text-amber-400" />
      <p class="leading-relaxed">
        {t('security.unsupportedBanner')}
      </p>
    </div>
  {/if}

  <!-- Error -->
  {#if error}
    <div
      role="alert"
      class="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-rose-500/30 bg-rose-500/10 px-5 py-4 text-sm text-rose-200"
    >
      <div class="flex items-center gap-2.5">
        <Icon name="alert" size={18} class="text-rose-400" />
        <span>{error}</span>
      </div>
      <button
        type="button"
        onclick={loadPasskeys}
        class="inline-flex min-h-[36px] cursor-pointer items-center gap-1.5 rounded-xl border border-rose-400/30 bg-rose-500/15 px-3 text-xs font-medium text-rose-100 transition-colors hover:bg-rose-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400"
      >
        <Icon name="refresh" size={14} />
        <span>{t('common.retry')}</span>
      </button>
    </div>
  {/if}

  <!-- Passkeys List Card -->
  <Card padding="p-0" class="overflow-hidden">
    <div class="flex flex-wrap items-center justify-between gap-2 border-b border-white/8 bg-zinc-950/35 px-5 py-4 sm:px-6">
      <div class="flex items-center gap-2.5">
        <Icon name="fingerprint" size={18} class="text-emerald-400" />
        <h2 class="text-sm font-semibold text-zinc-100">{t('security.listTitle')}</h2>
      </div>
      <span class="font-mono-num rounded-full border border-white/10 bg-zinc-900 px-2.5 py-0.5 text-xs text-zinc-300">
        {passkeys.length} / {MAX_PASSKEYS}
      </span>
    </div>

    {#if loading && passkeys.length === 0}
      <div class="space-y-3 p-5 sm:p-6">
        {#each [1, 2, 3] as n (n)}
          <div class="h-14 animate-pulse rounded-xl bg-zinc-900"></div>
        {/each}
      </div>
    {:else if passkeys.length === 0}
      <div class="flex flex-col items-center justify-center px-6 py-14 text-center">
        <div
          class="mb-3.5 flex h-12 w-12 items-center justify-center rounded-2xl border border-white/10 bg-zinc-900 text-zinc-400"
        >
          <Icon name="fingerprint" size={22} />
        </div>
        <h3 class="text-sm font-semibold text-zinc-100">{t('security.emptyTitle')}</h3>
        <p class="mt-1.5 max-w-sm text-xs leading-relaxed text-zinc-400">
          {#if passkeySupported}
            {t('security.emptyDescSupported')}
          {:else}
            {t('security.emptyDescUnsupported')}
          {/if}
        </p>
        {#if passkeySupported}
          <button
            type="button"
            onclick={openRegisterModal}
            class="mt-5 inline-flex min-h-[40px] cursor-pointer items-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400"
          >
            <Icon name="plus" size={16} />
            <span>{t('security.addPasskey')}</span>
          </button>
        {/if}
      </div>
    {:else}
      <!-- Desktop table -->
      <div class="hidden overflow-x-auto md:block">
        <table class="w-full text-left text-sm">
          <thead>
            <tr class="border-b border-white/8 bg-zinc-950/45 text-xs font-medium text-zinc-400">
              <th class="px-6 py-3.5">{t('security.colName')}</th>
              <th class="px-4 py-3.5">{t('security.colDevice')}</th>
              <th class="px-4 py-3.5">{t('security.colCreatedAt')}</th>
              <th class="px-4 py-3.5">{t('security.colLastUsed')}</th>
              <th class="px-6 py-3.5 text-right">{t('security.colActions')}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-white/6">
            {#each passkeys as pk (pk.id)}
              {const attach = $derived(attachmentMeta(pk.attachment))}
              {const syncBadge = $derived(syncBadgeMeta(pk))}
              <tr class="transition-colors hover:bg-white/4">
                <td class="px-6 py-4">
                  <div class="flex items-center gap-3">
                    <div
                      class="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg border border-emerald-500/20 bg-emerald-500/10 text-emerald-400"
                    >
                      <Icon name={attach?.icon ?? 'fingerprint'} size={17} />
                    </div>
                    <span class="max-w-[260px] truncate font-medium text-zinc-100" title={pk.name}>
                      {pk.name}
                    </span>
                  </div>
                </td>

                <td class="px-4 py-4">
                  <div class="flex flex-wrap items-center gap-1.5">
                    <span
                      class={`inline-flex items-center rounded-full border px-2.5 py-0.5 text-xs font-medium whitespace-nowrap ${syncBadge.className}`}
                    >
                      {syncBadge.label}
                    </span>
                    {#if attach}
                      <span
                        class="inline-flex items-center rounded-full border border-white/12 bg-zinc-800/80 px-2.5 py-0.5 text-xs font-medium whitespace-nowrap text-zinc-300"
                      >
                        {attach.label}
                      </span>
                    {/if}
                  </div>
                </td>

                <td class="font-mono-num whitespace-nowrap px-4 py-4 text-xs text-zinc-400">
                  {formatDateTime(pk.created_at)}
                </td>

                <td
                  class={`font-mono-num whitespace-nowrap px-4 py-4 text-xs ${
                    pk.last_used_at ? 'text-zinc-300' : 'text-zinc-500'
                  }`}
                >
                  {pk.last_used_at ? formatDateTime(pk.last_used_at) : t('security.neverUsed')}
                </td>

                <td class="px-6 py-4">
                  <div class="flex items-center justify-end">
                    <button
                      type="button"
                      onclick={() => (deleteTarget = pk)}
                      class="inline-flex min-h-[34px] cursor-pointer items-center gap-1.5 rounded-lg px-2.5 text-xs font-medium text-rose-300 transition-colors hover:bg-rose-500/12 hover:text-rose-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400/70"
                    >
                      <Icon name="trash" size={13} />
                      <span>{t('common.delete')}</span>
                    </button>
                  </div>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>

      <!-- Mobile cards -->
      <div class="divide-y divide-white/8 md:hidden">
        {#each passkeys as pk (pk.id)}
          {const attach = $derived(attachmentMeta(pk.attachment))}
          {const syncBadge = $derived(syncBadgeMeta(pk))}
          <div class="space-y-3 p-4">
            <div class="flex items-start justify-between gap-2.5">
              <div class="flex min-w-0 items-center gap-2.5">
                <div
                  class="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg border border-emerald-500/20 bg-emerald-500/10 text-emerald-400"
                >
                  <Icon name={attach?.icon ?? 'fingerprint'} size={17} />
                </div>
                <div class="min-w-0">
                  <div class="truncate font-medium text-zinc-100" title={pk.name}>{pk.name}</div>
                  <div class="mt-1 flex flex-wrap items-center gap-1.5">
                    <span
                      class={`inline-flex items-center rounded-full border px-2 py-0.5 text-[11px] font-medium whitespace-nowrap ${syncBadge.className}`}
                    >
                      {syncBadge.label}
                    </span>
                    {#if attach}
                      <span
                        class="inline-flex items-center rounded-full border border-white/12 bg-zinc-800/80 px-2 py-0.5 text-[11px] font-medium whitespace-nowrap text-zinc-300"
                      >
                        {attach.label}
                      </span>
                    {/if}
                  </div>
                </div>
              </div>
            </div>

            <div class="grid grid-cols-1 gap-1.5 rounded-xl border border-white/6 bg-zinc-950/50 px-3 py-2.5 text-xs">
              <div class="flex items-center justify-between gap-2">
                <span class="text-zinc-400">{t('security.colCreatedAt')}</span>
                <span class="font-mono-num text-zinc-300">{formatDateTime(pk.created_at)}</span>
              </div>
              <div class="flex items-center justify-between gap-2">
                <span class="text-zinc-400">{t('security.colLastUsedShort')}</span>
                <span class={`font-mono-num ${pk.last_used_at ? 'text-zinc-300' : 'text-zinc-500'}`}>
                  {pk.last_used_at ? formatDateTime(pk.last_used_at) : t('security.neverUsed')}
                </span>
              </div>
            </div>

            <div class="flex justify-end">
              <button
                type="button"
                onclick={() => (deleteTarget = pk)}
                class="inline-flex min-h-[40px] w-full cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-rose-500/25 bg-rose-500/10 px-3 text-xs font-medium text-rose-200 transition-colors hover:bg-rose-500/20 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400/70"
              >
                <Icon name="trash" size={13} />
                <span>{t('security.deletePasskey')}</span>
              </button>
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </Card>
</div>

<!-- Register Passkey Modal -->
<Modal
  open={registerOpen}
  title={t('security.modalTitle')}
  description={t('security.modalDesc')}
  size="sm"
  onclose={() => {
    if (!registering) registerOpen = false;
  }}
  dismissible={!registering}
>
  <form id="register-passkey-form" onsubmit={submitRegister} class="space-y-4" novalidate>
    {#if registerError}
      <div
        role="alert"
        class="flex items-start gap-2 rounded-xl border border-rose-500/30 bg-rose-500/10 px-3.5 py-2.5 text-xs text-rose-200"
      >
        <Icon name="alert" size={15} class="mt-0.5 text-rose-400" />
        <div class="min-w-0 leading-snug">
          <span class="block break-words">{registerError}</span>
          {#if registerErrorDetail}
            <span class="mt-1 block break-all font-mono text-[11px] leading-snug text-rose-300/70">
              {registerErrorDetail}
            </span>
          {/if}
        </div>
      </div>
    {/if}

    {#if platformAuthAvailable === false}
      <div
        role="status"
        class="flex items-start gap-2 rounded-xl border border-sky-500/30 bg-sky-500/10 px-3.5 py-2.5 text-xs text-sky-200"
      >
        <Icon name="info" size={15} class="mt-0.5 text-sky-400" />
        <p class="min-w-0 break-words leading-relaxed">
          {t('security.noPlatformNotice')}
        </p>
      </div>
    {/if}

    <div class="space-y-1.5">
      <label for="pk-current-password" class="block text-sm font-medium text-zinc-200">
        {t('security.currentPasswordLabel')}
      </label>
      <div class="relative">
        <input
          id="pk-current-password"
          type={registerShowPassword ? 'text' : 'password'}
          data-autofocus
          autocomplete="current-password"
          disabled={registering}
          bind:value={registerPassword}
          placeholder={t('security.currentPasswordPlaceholder')}
          required
          class="block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 pr-11 pl-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 transition-colors focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25 disabled:opacity-60"
        />
        <button
          type="button"
          onclick={() => (registerShowPassword = !registerShowPassword)}
          aria-label={registerShowPassword ? t('common.hidePassword') : t('common.showPassword')}
          aria-pressed={registerShowPassword}
          disabled={registering}
          class="absolute inset-y-0 right-0 flex w-11 cursor-pointer items-center justify-center rounded-r-xl text-zinc-400 transition-colors hover:text-zinc-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/60 disabled:opacity-50"
        >
          <Icon name={registerShowPassword ? 'eye-off' : 'eye'} size={16} />
        </button>
      </div>
    </div>

    <div class="space-y-1.5">
      <div class="flex items-center justify-between gap-2">
        <label for="pk-name" class="block text-sm font-medium text-zinc-200">
          {t('security.nameLabel')}<span class="text-xs font-normal text-zinc-400">{t('common.optionalSuffix')}</span>
        </label>
        <span class="font-mono-num text-[11px] text-zinc-500">
          {registerName.length}/{MAX_PASSKEY_NAME_LENGTH}
        </span>
      </div>
      <input
        id="pk-name"
        type="text"
        maxlength={MAX_PASSKEY_NAME_LENGTH}
        disabled={registering}
        bind:value={registerName}
        placeholder={t('security.namePlaceholder')}
        class="block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 transition-colors focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25 disabled:opacity-60"
      />
      <p class="text-xs text-zinc-400">
        {t('security.nameHint')}
      </p>
    </div>
  </form>

  {#snippet footer()}
    <button
      type="button"
      disabled={registering}
      onclick={() => (registerOpen = false)}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-50"
    >
      {t('common.cancel')}
    </button>
    <button
      type="submit"
      form="register-passkey-form"
      disabled={registering}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:cursor-not-allowed disabled:opacity-60"
    >
      {#if registering}
        <Icon name="spinner" size={16} />
        <span>{registerBusyLabel}</span>
      {:else}
        <Icon name="fingerprint" size={16} />
        <span>{t('security.startRegister')}</span>
      {/if}
    </button>
  {/snippet}
</Modal>

<!-- Delete Confirm Dialog -->
<ConfirmDialog
  open={deleteTarget !== null}
  title={t('security.confirmDeleteTitle')}
  message={deleteTarget ? t('security.confirmDeleteMsg', { name: deleteTarget.name }) : ''}
  confirmLabel={t('common.confirmDelete')}
  busy={deleting}
  onconfirm={confirmDelete}
  oncancel={() => {
    if (!deleting) deleteTarget = null;
  }}
/>
