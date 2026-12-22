<script lang="ts">
  import { onMount } from 'svelte';
  import { api, ApiError } from '../lib/api';
  import Icon from '../lib/components/Icon.svelte';
  import Logo from '../lib/components/Logo.svelte';
  import { authStore } from '../lib/stores/auth.svelte';
  import { router } from '../lib/stores/router.svelte';
  import {
    getPasskeyAssertion,
    getPasskeyErrorDetail,
    getPasskeyLoginErrorMessage,
    isPasskeySupported,
    isPlatformAuthenticatorAvailable
  } from '../lib/webauthn';

  let username = $state('');
  let password = $state('');
  let showPassword = $state(false);
  let submitting = $state(false);
  let passkeySubmitting = $state(false);
  let errorMessage = $state<string | null>(null);
  let errorDetail = $state<string | null>(null);
  let platformAuthAvailable = $state<boolean | null>(null);
  const busy = $derived(submitting || passkeySubmitting);

  onMount(() => {
    let disposed = false;
    void isPlatformAuthenticatorAvailable().then((available) => {
      if (!disposed) {
        platformAuthAvailable = available;
      }
    });
    return () => {
      disposed = true;
    };
  });

  $effect(() => {
    if (authStore.isAuthenticated) {
      router.navigate('/', { replace: true });
    }
  });

  async function handleSubmit(event: SubmitEvent) {
    event.preventDefault();
    errorMessage = null;
    errorDetail = null;

    const trimmedUser = username.trim();
    if (!trimmedUser) {
      errorMessage = '請輸入帳號';
      return;
    }
    if (!password) {
      errorMessage = '請輸入密碼';
      return;
    }

    submitting = true;
    try {
      await authStore.login(trimmedUser, password);
      router.navigate('/', { replace: true });
    } catch (err) {
      if (err instanceof ApiError) {
        if (err.status === 401) {
          errorMessage = '帳號或密碼錯誤，請重新確認。';
        } else if (err.status === 403) {
          errorMessage = '此帳號已被停用，請聯絡系統管理員。';
        } else {
          errorMessage = err.message;
        }
      } else {
        errorMessage = '登入失敗，請稍後再試。';
      }
    } finally {
      submitting = false;
    }
  }

  async function handlePasskeyLogin() {
    if (busy) return;
    errorMessage = null;
    errorDetail = null;

    if (!isPasskeySupported()) {
      errorMessage = '此瀏覽器不支援 Passkey 登入。';
      return;
    }

    passkeySubmitting = true;
    try {
      const trimmedUser = username.trim();
      const beginRes = await api.passkeyLoginBegin(trimmedUser || undefined);
      const credential = await getPasskeyAssertion(beginRes.publicKey);
      const loginRes = await api.passkeyLoginFinish(beginRes.session_id, credential);
      authStore.completeLogin(loginRes);
      router.navigate('/', { replace: true });
    } catch (err) {
      errorMessage = getPasskeyLoginErrorMessage(err, platformAuthAvailable !== false);
      errorDetail = err instanceof DOMException ? getPasskeyErrorDetail(err) : null;
    } finally {
      passkeySubmitting = false;
    }
  }
</script>

<main class="bg-console-grid flex min-h-screen w-full items-center justify-center px-4 py-8 sm:py-10">
  <div class="w-full max-w-[410px]">
    <!-- Brand Header -->
    <div class="mb-7 flex flex-col items-center text-center">
      <div class="mb-4 rounded-2xl border border-white/10 bg-zinc-950/90 p-2 shadow-xl shadow-black/50">
        <Logo size={42} />
      </div>
      <h1 class="text-2xl font-semibold tracking-tight text-zinc-50">RTMP Relay Console</h1>
      <p class="mt-1.5 text-sm text-zinc-400">多平台 RTMP / RTMPS 即時轉推控制台</p>
    </div>

    <!-- Login Card -->
    <div class="console-card rounded-2xl p-6 sm:p-8">
      <form onsubmit={handleSubmit} class="space-y-4" novalidate>
        {#if errorMessage}
          <div
            role="alert"
            class="flex items-start gap-2.5 rounded-xl border border-rose-500/35 bg-rose-500/10 px-3.5 py-3 text-sm text-rose-200"
          >
            <Icon name="alert" size={17} class="mt-0.5 text-rose-400" />
            <div class="min-w-0 leading-snug">
              <span class="block break-words">{errorMessage}</span>
              {#if errorDetail}
                <span class="mt-1 block break-all font-mono text-[11px] leading-snug text-rose-300/70">
                  {errorDetail}
                </span>
              {/if}
            </div>
          </div>
        {/if}

        <div class="space-y-1.5">
          <label for="login-username" class="block text-sm font-medium text-zinc-200">
            帳號
          </label>
          <input
            id="login-username"
            name="username"
            type="text"
            autocomplete="username webauthn"
            autocapitalize="none"
            spellcheck="false"
            disabled={busy}
            bind:value={username}
            placeholder="輸入管理員或使用者帳號"
            class="block min-h-[44px] w-full rounded-xl border border-white/12 bg-zinc-950/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 transition-colors focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25 disabled:opacity-60"
          />
        </div>

        <div class="space-y-1.5">
          <label for="login-password" class="block text-sm font-medium text-zinc-200">
            密碼
          </label>
          <div class="relative">
            <input
              id="login-password"
              name="password"
              type={showPassword ? 'text' : 'password'}
              autocomplete="current-password"
              disabled={busy}
              bind:value={password}
              placeholder="輸入密碼"
              class="block min-h-[44px] w-full rounded-xl border border-white/12 bg-zinc-950/80 pr-11 pl-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 transition-colors focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25 disabled:opacity-60"
            />
            <button
              type="button"
              onclick={() => (showPassword = !showPassword)}
              aria-label={showPassword ? '隱藏密碼' : '顯示密碼'}
              aria-pressed={showPassword}
              disabled={busy}
              class="absolute inset-y-0 right-0 flex w-11 cursor-pointer items-center justify-center rounded-r-xl text-zinc-400 transition-colors hover:text-zinc-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/60 disabled:opacity-50"
            >
              <Icon name={showPassword ? 'eye-off' : 'eye'} size={17} />
            </button>
          </div>
        </div>

        <button
          type="submit"
          disabled={busy}
          class="mt-2 inline-flex min-h-[44px] w-full cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-all duration-150 hover:bg-emerald-400 active:scale-[0.99] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/80 focus-visible:ring-offset-2 focus-visible:ring-offset-zinc-950 disabled:cursor-not-allowed disabled:opacity-65 disabled:active:scale-100"
        >
          {#if submitting}
            <Icon name="spinner" size={17} />
            <span>驗證登入中…</span>
          {:else}
            <span>登入控制台</span>
          {/if}
        </button>
      </form>

      <div class="my-5 flex items-center gap-3">
        <div class="h-px flex-1 bg-white/10" aria-hidden="true"></div>
        <span class="text-xs font-medium text-zinc-400">或</span>
        <div class="h-px flex-1 bg-white/10" aria-hidden="true"></div>
      </div>

      <button
        type="button"
        onclick={handlePasskeyLogin}
        disabled={busy}
        class="inline-flex min-h-[44px] w-full cursor-pointer items-center justify-center gap-2 rounded-xl border border-white/12 bg-zinc-900/80 px-4 text-sm font-medium text-zinc-100 transition-all duration-150 hover:border-emerald-500/35 hover:bg-zinc-900 active:scale-[0.99] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 focus-visible:ring-offset-2 focus-visible:ring-offset-zinc-950 disabled:cursor-not-allowed disabled:opacity-65 disabled:active:scale-100"
      >
        {#if passkeySubmitting}
          <Icon name="spinner" size={17} class="text-emerald-400" />
          <span>驗證 Passkey 中…</span>
        {:else}
          <Icon name="fingerprint" size={18} class="text-emerald-400" />
          <span>使用 Passkey 登入</span>
        {/if}
      </button>
    </div>
  </div>
</main>
