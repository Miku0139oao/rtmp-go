<script lang="ts">
  import { onMount } from 'svelte';
  import { api, ApiError } from '../lib/api';
  import Card from '../lib/components/Card.svelte';
  import ConfirmDialog from '../lib/components/ConfirmDialog.svelte';
  import Icon from '../lib/components/Icon.svelte';
  import Modal from '../lib/components/Modal.svelte';
  import { formatDateTime } from '../lib/format';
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
        return '驗證密碼中…';
      case 'ceremony':
        return '等待裝置驗證…';
      case 'finish':
        return '儲存中…';
    }
  });

  function attachmentMeta(attachment: string): { label: string; icon: 'fingerprint' | 'key' } | null {
    if (attachment === 'platform') {
      return { label: '裝置內建', icon: 'fingerprint' };
    }
    if (attachment === 'cross-platform') {
      return { label: '外部安全金鑰', icon: 'key' };
    }
    return null;
  }

  function syncBadgeMeta(pk: Passkey): { label: string; className: string } {
    if (pk.backup_state) {
      return {
        label: '已同步',
        className: 'border-emerald-500/35 bg-emerald-500/12 text-emerald-300'
      };
    }
    if (pk.backup_eligible) {
      return {
        label: '可同步',
        className: 'border-sky-500/30 bg-sky-500/10 text-sky-300'
      };
    }
    return {
      label: '僅此裝置',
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
      error = err instanceof Error ? err.message : '無法載入 Passkey 清單';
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
      registerError = '此瀏覽器不支援新增 Passkey。';
      return;
    }
    if (!registerPassword) {
      registerError = '請輸入目前密碼以確認身分。';
      return;
    }

    const trimmedName = registerName.trim();
    if (trimmedName.length > MAX_PASSKEY_NAME_LENGTH) {
      registerError = `Passkey 名稱最多 ${MAX_PASSKEY_NAME_LENGTH} 個字元。`;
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
      toast.success(`已新增 Passkey「${res.passkey.name}」`);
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
      toast.success(`已刪除 Passkey「${target.name}」`);
      deleteTarget = null;
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) return;
      toast.error(err instanceof Error ? err.message : '刪除 Passkey 失敗');
    } finally {
      deleting = false;
    }
  }
</script>

<div class="space-y-6">
  <!-- Header -->
  <div class="flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between">
    <div>
      <h1 class="text-2xl font-semibold tracking-tight text-zinc-50">帳號安全</h1>
      <p class="mt-1 text-sm text-zinc-400">
        管理登入方式：Passkey 可讓你用指紋、Face ID、Windows Hello 或安全金鑰登入，不必輸入密碼。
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
        <span>重新整理</span>
      </button>
      <button
        type="button"
        onclick={openRegisterModal}
        disabled={!passkeySupported}
        title={passkeySupported ? '新增 Passkey' : '此瀏覽器或連線環境不支援 Passkey'}
        class="inline-flex min-h-[40px] flex-1 cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:cursor-not-allowed disabled:opacity-50 sm:flex-none"
      >
        <Icon name="plus" size={16} />
        <span>新增 Passkey</span>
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
        目前瀏覽器或連線環境不支援 Passkey（WebAuthn 需要 HTTPS 或 localhost）。您仍可檢視或刪除既有的 Passkey。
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
        <span>重試</span>
      </button>
    </div>
  {/if}

  <!-- Passkeys List Card -->
  <Card padding="p-0" class="overflow-hidden">
    <div class="flex flex-wrap items-center justify-between gap-2 border-b border-white/8 bg-zinc-950/35 px-5 py-4 sm:px-6">
      <div class="flex items-center gap-2.5">
        <Icon name="fingerprint" size={18} class="text-emerald-400" />
        <h2 class="text-sm font-semibold text-zinc-100">已註冊的 Passkey</h2>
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
        <h3 class="text-sm font-semibold text-zinc-100">尚未建立 Passkey</h3>
        <p class="mt-1.5 max-w-sm text-xs leading-relaxed text-zinc-400">
          {#if passkeySupported}
            點擊「新增 Passkey」綁定此裝置的生物辨識或安全金鑰，之後就能快速免密碼登入控制台；原本的密碼登入仍會保留。
          {:else}
            目前瀏覽器或連線環境不支援建立 Passkey，請改用支援 WebAuthn 的瀏覽器並透過 HTTPS 或 localhost 開啟。
          {/if}
        </p>
        {#if passkeySupported}
          <button
            type="button"
            onclick={openRegisterModal}
            class="mt-5 inline-flex min-h-[40px] cursor-pointer items-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400"
          >
            <Icon name="plus" size={16} />
            <span>新增 Passkey</span>
          </button>
        {/if}
      </div>
    {:else}
      <!-- Desktop table -->
      <div class="hidden overflow-x-auto md:block">
        <table class="w-full text-left text-sm">
          <thead>
            <tr class="border-b border-white/8 bg-zinc-950/45 text-xs font-medium text-zinc-400">
              <th class="px-6 py-3.5">名稱</th>
              <th class="px-4 py-3.5">裝置與同步狀態</th>
              <th class="px-4 py-3.5">建立時間</th>
              <th class="px-4 py-3.5">最後使用時間</th>
              <th class="px-6 py-3.5 text-right">操作</th>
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
                  {pk.last_used_at ? formatDateTime(pk.last_used_at) : '尚未使用'}
                </td>

                <td class="px-6 py-4">
                  <div class="flex items-center justify-end">
                    <button
                      type="button"
                      onclick={() => (deleteTarget = pk)}
                      class="inline-flex min-h-[34px] cursor-pointer items-center gap-1.5 rounded-lg px-2.5 text-xs font-medium text-rose-300 transition-colors hover:bg-rose-500/12 hover:text-rose-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400/70"
                    >
                      <Icon name="trash" size={13} />
                      <span>刪除</span>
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
                <span class="text-zinc-400">建立時間</span>
                <span class="font-mono-num text-zinc-300">{formatDateTime(pk.created_at)}</span>
              </div>
              <div class="flex items-center justify-between gap-2">
                <span class="text-zinc-400">最後使用</span>
                <span class={`font-mono-num ${pk.last_used_at ? 'text-zinc-300' : 'text-zinc-500'}`}>
                  {pk.last_used_at ? formatDateTime(pk.last_used_at) : '尚未使用'}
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
                <span>刪除 Passkey</span>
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
  title="新增 Passkey"
  description="需再次輸入目前密碼以確認身分；註冊時瀏覽器會要求指紋、Face ID、Windows Hello、手機或安全金鑰。"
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
          此裝置未偵測到 Windows Hello／指紋等平台驗證器。按「開始註冊」後，請在瀏覽器跳出的視窗選擇「使用手機或平板」掃描 QR 碼，或使用安全金鑰；若想用本機 Windows Hello，請先到 Windows 設定啟用 PIN。
        </p>
      </div>
    {/if}

    <div class="space-y-1.5">
      <label for="pk-current-password" class="block text-sm font-medium text-zinc-200">
        目前密碼
      </label>
      <div class="relative">
        <input
          id="pk-current-password"
          type={registerShowPassword ? 'text' : 'password'}
          data-autofocus
          autocomplete="current-password"
          disabled={registering}
          bind:value={registerPassword}
          placeholder="請輸入目前帳號密碼"
          required
          class="block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 pr-11 pl-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 transition-colors focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25 disabled:opacity-60"
        />
        <button
          type="button"
          onclick={() => (registerShowPassword = !registerShowPassword)}
          aria-label={registerShowPassword ? '隱藏密碼' : '顯示密碼'}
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
          Passkey 名稱 <span class="text-xs font-normal text-zinc-400">（選填）</span>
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
        placeholder="例如：MacBook Touch ID"
        class="block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 transition-colors focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25 disabled:opacity-60"
      />
      <p class="text-xs text-zinc-400">
        留空時會自動命名為「Passkey」，方便日後辨識裝置。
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
      取消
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
        <span>開始註冊</span>
      {/if}
    </button>
  {/snippet}
</Modal>

<!-- Delete Confirm Dialog -->
<ConfirmDialog
  open={deleteTarget !== null}
  title="確認刪除 Passkey"
  message={deleteTarget
    ? `確定要刪除 Passkey「${deleteTarget.name}」嗎？刪除後此 Passkey 將無法再用來登入，但您仍可使用帳號密碼登入。`
    : ''}
  confirmLabel="確認刪除"
  busy={deleting}
  onconfirm={confirmDelete}
  oncancel={() => {
    if (!deleting) deleteTarget = null;
  }}
/>
