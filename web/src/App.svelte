<script lang="ts">
  import { onMount } from 'svelte';
  import Icon from './lib/components/Icon.svelte';
  import Logo from './lib/components/Logo.svelte';
  import Sidebar from './lib/components/Sidebar.svelte';
  import Toast from './lib/components/Toast.svelte';
  import { i18n, t } from './lib/i18n/index.svelte';
  import { authStore } from './lib/stores/auth.svelte';
  import { router } from './lib/stores/router.svelte';
  import { statsStore } from './lib/stores/stats.svelte';
  import { streamsStore } from './lib/stores/streams.svelte';
  import { toast } from './lib/stores/toast.svelte';
  import AccessLog from './routes/AccessLog.svelte';
  import Alerts from './routes/Alerts.svelte';
  import AuditLog from './routes/AuditLog.svelte';
  import Dashboard from './routes/Dashboard.svelte';
  import Login from './routes/Login.svelte';
  import Recordings from './routes/Recordings.svelte';
  import Security from './routes/Security.svelte';
  import Settings from './routes/Settings.svelte';
  import StreamKeys from './routes/StreamKeys.svelte';
  import Streams from './routes/Streams.svelte';
  import Users from './routes/Users.svelte';

  let mobileNavOpen = $state(false);

  const knownPaths = new Set(['/', '/streams', '/stream-keys', '/recordings', '/security', '/settings', '/access-log', '/audit', '/alerts', '/users', '/login']);

  onMount(() => {
    router.init();
    authStore.init();
    return () => {
      router.destroy();
      statsStore.stop();
    };
  });

  // Start / stop shared WebSocket lifecycle based on authentication state.
  // Also reset per-session stores whenever the signed-in user identity changes
  // (login, logout, or switching accounts) so stale data never leaks across.
  let lastAuthUserId: number | null = null;
  $effect(() => {
    const userId = authStore.user?.id ?? null;
    if (userId !== lastAuthUserId) {
      lastAuthUserId = userId;
      statsStore.reset();
      streamsStore.reset();
      toast.reset();
    }
    if (authStore.isAuthenticated) {
      statsStore.start();
    } else {
      statsStore.stop();
    }
  });

  // Route guards once auth status is resolved
  $effect(() => {
    if (authStore.loading) return;
    // Initial session check failed for a non-401 reason: keep showing the
    // retryable error screen instead of redirecting to /login.
    if (!authStore.initialized && authStore.initError) return;

    if (!authStore.isAuthenticated) {
      if (router.path !== '/login') {
        router.navigate('/login', { replace: true });
      }
      return;
    }

    if (router.path === '/login') {
      router.navigate('/', { replace: true });
      return;
    }

    if ((router.path === '/users' || router.path === '/settings' || router.path === '/access-log' || router.path === '/audit' || router.path === '/alerts') && !authStore.isAdmin) {
      router.navigate('/', { replace: true });
    }
  });

  // Close mobile nav on route changes
  $effect(() => {
    void router.path;
    mobileNavOpen = false;
  });

  const currentPageTitle = $derived.by(() => {
    switch (router.path) {
      case '/':
        return t('nav.overview');
      case '/streams':
        return t('nav.streams');
      case '/stream-keys':
        return t('nav.streamKeys');
      case '/recordings':
        return t('nav.recordings');
      case '/security':
        return t('nav.security');
      case '/settings':
        return t('nav.settings');
      case '/access-log':
        return t('nav.accessLog');
      case '/audit':
        return t('nav.auditLog');
      case '/alerts':
        return t('nav.alerts');
      case '/users':
        return t('nav.users');
      default:
        return t('app.notFoundPageTitle');
    }
  });

  $effect(() => {
    void i18n.locale;
    if (typeof document === 'undefined') return;
    if (authStore.isAuthenticated && router.path !== '/login') {
      document.title = `${currentPageTitle} · ${t('app.titleSuffix')}`;
    } else {
      document.title = t('app.titleSuffix');
    }
  });

  const mobileWsMeta = $derived.by(() => {
    switch (statsStore.status) {
      case 'connected':
        return {
          label: t('app.wsMobile.connected'),
          badge: 'border-emerald-500/30 bg-emerald-500/10 text-emerald-300',
          dot: 'bg-emerald-400'
        };
      case 'connecting':
        return {
          label: t('app.wsMobile.connecting'),
          badge: 'border-amber-500/30 bg-amber-500/10 text-amber-300',
          dot: 'bg-amber-400'
        };
      case 'reconnecting':
        return {
          label: t('app.wsMobile.reconnecting'),
          badge: 'border-amber-500/30 bg-amber-500/10 text-amber-300',
          dot: 'bg-amber-400'
        };
      default:
        return {
          label: t('app.wsMobile.disconnected'),
          badge: 'border-rose-500/30 bg-rose-500/10 text-rose-300',
          dot: 'bg-rose-400'
        };
    }
  });

  const isNotFound = $derived(authStore.isAuthenticated && !knownPaths.has(router.path));
</script>

{#if authStore.loading}
  <div class="bg-console-grid flex min-h-screen w-full flex-col items-center justify-center gap-4 px-4">
    <div class="flex flex-col items-center gap-3">
      <Logo size={42} />
      <div class="flex items-center gap-2 text-sm text-zinc-300">
        <Icon name="spinner" size={16} class="text-emerald-400" />
        <span>{t('app.checkingSession')}</span>
      </div>
    </div>
  </div>
{:else if authStore.initError && !authStore.initialized}
  <div class="bg-console-grid flex min-h-screen w-full flex-col items-center justify-center gap-4 px-4">
    <div class="console-card flex w-full max-w-md flex-col items-center rounded-2xl px-6 py-10 text-center">
      <div
        class="mb-4 flex h-12 w-12 items-center justify-center rounded-2xl border border-rose-500/30 bg-rose-500/12 text-rose-300"
      >
        <Icon name="alert" size={24} />
      </div>
      <h1 class="text-lg font-semibold text-zinc-50">{t('app.cannotConnect')}</h1>
      <p class="mt-2 text-sm leading-relaxed text-zinc-400">{authStore.initError}</p>
      <button
        type="button"
        onclick={() => authStore.init()}
        class="mt-6 inline-flex min-h-[42px] cursor-pointer items-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400"
      >
        <Icon name="refresh" size={16} />
        <span>{t('common.retry')}</span>
      </button>
    </div>
  </div>
{:else if !authStore.isAuthenticated || router.path === '/login'}
  <Login />
{:else}
  <div class="min-h-screen bg-zinc-950 text-zinc-100">
    <Sidebar mobileOpen={mobileNavOpen} onclosemobile={() => (mobileNavOpen = false)} />

    <div class="flex min-h-screen flex-col lg:pl-64">
      <!-- Mobile top bar -->
      <header
        class="sticky top-0 z-20 flex h-14 items-center justify-between gap-3 border-b border-white/8 bg-zinc-950/88 px-4 backdrop-blur-md lg:hidden"
      >
        <div class="flex min-w-0 items-center gap-2.5">
          <button
            type="button"
            onclick={() => (mobileNavOpen = true)}
            aria-label={t('app.openMenu')}
            class="inline-flex h-10 w-10 shrink-0 cursor-pointer items-center justify-center rounded-xl border border-white/10 bg-zinc-900/80 text-zinc-200 transition-colors hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
          >
            <Icon name="menu" size={19} />
          </button>
          <span class="truncate text-sm font-semibold tracking-tight text-zinc-100">
            {currentPageTitle}
          </span>
        </div>

        <span
          class={`inline-flex shrink-0 items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-[11px] font-medium whitespace-nowrap ${mobileWsMeta.badge}`}
        >
          <span
            class={`h-1.5 w-1.5 rounded-full ${mobileWsMeta.dot}`}
            aria-hidden="true"
          ></span>
          <span>{mobileWsMeta.label}</span>
        </span>
      </header>

      <!-- Global WS Disconnected Banner -->
      {#if statsStore.status === 'reconnecting' || statsStore.status === 'disconnected'}
        <div
          role="status"
          class="flex flex-wrap items-center justify-between gap-2 border-b border-amber-500/25 bg-amber-500/10 px-4 py-2.5 text-xs text-amber-200 sm:px-6 lg:px-8"
        >
          <div class="flex min-w-0 items-center gap-2">
            <Icon name="wifi-off" size={15} class="shrink-0 text-amber-400" />
            <span class="min-w-0 break-words">
              {t('app.wsBannerPrefix')}{#if statsStore.status === 'reconnecting'}{t('app.wsBannerReconnecting', { seconds: statsStore.nextRetrySeconds, attempt: statsStore.reconnectAttempt })}{:else}{t('app.wsBannerDisconnected')}{/if}
            </span>
          </div>
          <button
            type="button"
            onclick={() => statsStore.retryNow()}
            class="inline-flex min-h-[30px] shrink-0 cursor-pointer items-center gap-1 rounded-lg border border-amber-400/30 bg-amber-500/15 px-2.5 text-xs font-medium text-amber-100 transition-colors hover:bg-amber-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-amber-400"
          >
            <Icon name="refresh" size={12} />
            <span>{t('app.wsReconnectNow')}</span>
          </button>
        </div>
      {/if}

      <main
        tabindex="-1"
        class="mx-auto w-full max-w-[1440px] flex-1 px-4 pt-5 pb-[max(1.5rem,env(safe-area-inset-bottom))] focus:outline-none sm:px-6 sm:py-6 lg:px-8 lg:py-8"
      >
        {#if router.path === '/'}
          <Dashboard />
        {:else if router.path === '/streams'}
          <Streams />
        {:else if router.path === '/stream-keys'}
          <StreamKeys />
        {:else if router.path === '/recordings'}
          <Recordings />
        {:else if router.path === '/security'}
          <Security />
        {:else if router.path === '/settings' && authStore.isAdmin}
          <Settings />
        {:else if router.path === '/access-log' && authStore.isAdmin}
          <AccessLog />
        {:else if router.path === '/audit' && authStore.isAdmin}
          <AuditLog />
        {:else if router.path === '/alerts' && authStore.isAdmin}
          <Alerts />
        {:else if router.path === '/users' && authStore.isAdmin}
          <Users />
        {:else if isNotFound}
          <div class="console-card mx-auto my-16 flex max-w-md flex-col items-center rounded-2xl px-6 py-12 text-center">
            <div class="font-mono-num mb-3 text-4xl font-semibold tracking-tight text-zinc-200">
              404
            </div>
            <h1 class="text-lg font-semibold text-zinc-50">{t('app.notFoundTitle')}</h1>
            <p class="mt-2 text-sm text-zinc-400">
              {t('app.notFoundDescPrefix')}<code class="font-mono-num rounded bg-zinc-800 px-1.5 py-0.5 text-zinc-200">{router.path}</code>{t('app.notFoundDescSuffix')}
            </p>
            <button
              type="button"
              onclick={() => router.navigate('/')}
              class="mt-6 inline-flex min-h-[42px] cursor-pointer items-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400"
            >
              <Icon name="dashboard" size={16} />
              <span>{t('app.backToOverview')}</span>
            </button>
          </div>
        {/if}
      </main>
    </div>
  </div>
{/if}

<Toast />
