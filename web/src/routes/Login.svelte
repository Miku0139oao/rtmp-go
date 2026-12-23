<script lang="ts">
  import { onMount } from 'svelte';
  import { api, ApiError } from '../lib/api';
  import Icon from '../lib/components/Icon.svelte';
  import LanguageSwitcher from '../lib/components/LanguageSwitcher.svelte';
  import Logo from '../lib/components/Logo.svelte';
  import { t } from '../lib/i18n/index.svelte';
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
      errorMessage = t('login.usernameRequired');
      return;
    }
    if (!password) {
      errorMessage = t('login.passwordRequired');
      return;
    }

    submitting = true;
    try {
      await authStore.login(trimmedUser, password);
      router.navigate('/', { replace: true });
    } catch (err) {
      if (err instanceof ApiError) {
        if (err.status === 401) {
          errorMessage = t('login.invalidCredentials');
        } else if (err.status === 403) {
          errorMessage = t('login.accountDisabled');
        } else {
          errorMessage = err.message;
        }
      } else {
        errorMessage = t('login.failed');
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
      errorMessage = t('login.passkeyUnsupported');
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

<main class="bg-console-grid relative flex min-h-screen w-full items-center justify-center px-4 pt-18 pb-8 sm:py-10">
  <div class="absolute top-4 right-4 z-10 sm:top-6 sm:right-6">
    <LanguageSwitcher />
  </div>

  <div class="w-full max-w-[410px]">
    <!-- Brand Header -->
    <div class="mb-7 flex flex-col items-center text-center">
      <div class="mb-4 rounded-2xl border border-white/10 bg-zinc-950/90 p-2 shadow-xl shadow-black/50">
        <Logo size={42} />
      </div>
      <h1 class="text-2xl font-semibold tracking-tight text-zinc-50">RTMP Relay Console</h1>
      <p class="mt-1.5 text-sm text-zinc-400">{t('login.subtitle')}</p>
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
            {t('login.usernameLabel')}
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
            placeholder={t('login.usernamePlaceholder')}
            class="block min-h-[44px] w-full rounded-xl border border-white/12 bg-zinc-950/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 transition-colors focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25 disabled:opacity-60"
          />
        </div>

        <div class="space-y-1.5">
          <label for="login-password" class="block text-sm font-medium text-zinc-200">
            {t('login.passwordLabel')}
          </label>
          <div class="relative">
            <input
              id="login-password"
              name="password"
              type={showPassword ? 'text' : 'password'}
              autocomplete="current-password"
              disabled={busy}
              bind:value={password}
              placeholder={t('login.passwordPlaceholder')}
              class="block min-h-[44px] w-full rounded-xl border border-white/12 bg-zinc-950/80 pr-11 pl-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 transition-colors focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25 disabled:opacity-60"
            />
            <button
              type="button"
              onclick={() => (showPassword = !showPassword)}
              aria-label={showPassword ? t('common.hidePassword') : t('common.showPassword')}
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
            <span>{t('login.submitting')}</span>
          {:else}
            <span>{t('login.submit')}</span>
          {/if}
        </button>
      </form>

      <div class="my-5 flex items-center gap-3">
        <div class="h-px flex-1 bg-white/10" aria-hidden="true"></div>
        <span class="text-xs font-medium text-zinc-400">{t('login.or')}</span>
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
          <span>{t('login.passkeySubmitting')}</span>
        {:else}
          <Icon name="fingerprint" size={18} class="text-emerald-400" />
          <span>{t('login.passkeyButton')}</span>
        {/if}
      </button>
    </div>
  </div>
</main>
