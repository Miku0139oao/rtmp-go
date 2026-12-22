<script lang="ts">
  import { ApiError } from '../lib/api';
  import Icon from '../lib/components/Icon.svelte';
  import Logo from '../lib/components/Logo.svelte';
  import { authStore } from '../lib/stores/auth.svelte';
  import { router } from '../lib/stores/router.svelte';

  let username = $state('');
  let password = $state('');
  let showPassword = $state(false);
  let submitting = $state(false);
  let errorMessage = $state<string | null>(null);

  $effect(() => {
    if (authStore.isAuthenticated) {
      router.navigate('/', { replace: true });
    }
  });

  async function handleSubmit(event: SubmitEvent) {
    event.preventDefault();
    errorMessage = null;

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
</script>

<main class="bg-console-grid flex min-h-screen w-full items-center justify-center px-4 py-10">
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
    <div class="console-card rounded-2xl p-6 sm:p-7">
      <form onsubmit={handleSubmit} class="space-y-4" novalidate>
        {#if errorMessage}
          <div
            role="alert"
            class="flex items-start gap-2.5 rounded-xl border border-rose-500/35 bg-rose-500/10 px-3.5 py-3 text-sm text-rose-200"
          >
            <Icon name="alert" size={17} class="mt-0.5 text-rose-400" />
            <span class="leading-snug">{errorMessage}</span>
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
            autocomplete="username"
            autocapitalize="none"
            spellcheck="false"
            disabled={submitting}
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
              disabled={submitting}
              bind:value={password}
              placeholder="輸入密碼"
              class="block min-h-[44px] w-full rounded-xl border border-white/12 bg-zinc-950/80 pr-11 pl-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 transition-colors focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25 disabled:opacity-60"
            />
            <button
              type="button"
              onclick={() => (showPassword = !showPassword)}
              aria-label={showPassword ? '隱藏密碼' : '顯示密碼'}
              aria-pressed={showPassword}
              class="absolute inset-y-0 right-0 flex w-11 cursor-pointer items-center justify-center rounded-r-xl text-zinc-400 transition-colors hover:text-zinc-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/60"
            >
              <Icon name={showPassword ? 'eye-off' : 'eye'} size={17} />
            </button>
          </div>
        </div>

        <button
          type="submit"
          disabled={submitting}
          class="mt-2 inline-flex min-h-[44px] w-full cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/80 focus-visible:ring-offset-2 focus-visible:ring-offset-zinc-950 disabled:cursor-not-allowed disabled:opacity-65"
        >
          {#if submitting}
            <Icon name="spinner" size={17} />
            <span>驗證登入中…</span>
          {:else}
            <span>登入控制台</span>
          {/if}
        </button>
      </form>
    </div>

    <p class="mt-5 text-center text-xs text-zinc-400">
      使用 HttpOnly Cookie 驗證連線，所有操作僅限同源 API 存取。
    </p>
  </div>
</main>
