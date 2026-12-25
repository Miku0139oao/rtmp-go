<script lang="ts">
  import { t, type MessageKey } from '../i18n/index.svelte';
  import { authStore } from '../stores/auth.svelte';
  import { router } from '../stores/router.svelte';
  import { statsStore } from '../stores/stats.svelte';
  import Icon, { type IconName } from './Icon.svelte';
  import LanguageSwitcher from './LanguageSwitcher.svelte';
  import Logo from './Logo.svelte';

  let {
    mobileOpen = false,
    onclosemobile
  }: {
    mobileOpen?: boolean;
    onclosemobile?: () => void;
  } = $props();

  interface NavItem {
    path: string;
    labelKey: MessageKey;
    icon: IconName;
    adminOnly?: boolean;
  }

  const navItems: NavItem[] = [
    { path: '/', labelKey: 'nav.overview', icon: 'dashboard' },
    { path: '/streams', labelKey: 'nav.streams', icon: 'streams' },
    { path: '/stream-keys', labelKey: 'nav.streamKeys', icon: 'keys' },
    { path: '/recordings', labelKey: 'nav.recordings', icon: 'video' },
    { path: '/security', labelKey: 'nav.security', icon: 'shield' },
    { path: '/settings', labelKey: 'nav.settings', icon: 'settings', adminOnly: true },
    { path: '/access-log', labelKey: 'nav.accessLog', icon: 'log', adminOnly: true },
    { path: '/audit', labelKey: 'nav.auditLog', icon: 'clipboard-list', adminOnly: true },
    { path: '/alerts', labelKey: 'nav.alerts', icon: 'bell', adminOnly: true },
    { path: '/users', labelKey: 'nav.users', icon: 'users', adminOnly: true }
  ];

  const visibleNav = $derived(navItems.filter((item) => !item.adminOnly || authStore.isAdmin));

  const wsMeta = $derived.by(() => {
    switch (statsStore.status) {
      case 'connected':
        return {
          label: t('app.wsSidebar.connected'),
          dot: 'bg-emerald-400',
          box: 'border-emerald-500/25 bg-emerald-500/8 text-emerald-300',
          icon: 'wifi' as IconName
        };
      case 'connecting':
        return {
          label: t('app.wsSidebar.connecting'),
          dot: 'bg-amber-400',
          box: 'border-amber-500/25 bg-amber-500/8 text-amber-300',
          icon: 'wifi' as IconName
        };
      case 'reconnecting':
        return {
          label: t('app.wsSidebar.reconnecting', { seconds: statsStore.nextRetrySeconds }),
          dot: 'bg-amber-400',
          box: 'border-amber-500/25 bg-amber-500/8 text-amber-300',
          icon: 'wifi-off' as IconName
        };
      default:
        return {
          label: t('app.wsSidebar.disconnected'),
          dot: 'bg-rose-400',
          box: 'border-rose-500/25 bg-rose-500/8 text-rose-300',
          icon: 'wifi-off' as IconName
        };
    }
  });

  function go(path: string, event: MouseEvent) {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) {
      return;
    }
    event.preventDefault();
    router.navigate(path);
    onclosemobile?.();
  }

  function isActive(path: string): boolean {
    if (path === '/') return router.path === '/';
    return router.path === path || router.path.startsWith(`${path}/`);
  }

  async function handleLogout() {
    onclosemobile?.();
    statsStore.reset();
    await authStore.logout();
  }

  function handleWindowKeydown(event: KeyboardEvent) {
    if (mobileOpen && event.key === 'Escape') {
      onclosemobile?.();
    }
  }
</script>

<svelte:window onkeydown={handleWindowKeydown} />

{#snippet sidebarContent(isMobile: boolean)}
  <div class="flex h-full flex-col bg-zinc-950/98">
    <!-- Brand -->
    <div class="flex h-16 shrink-0 items-center justify-between border-b border-white/8 px-4">
      <a
        href="/"
        onclick={(e) => go('/', e)}
        class="flex min-w-0 items-center gap-3 rounded-lg focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
      >
        <Logo size={32} />
        <div class="min-w-0">
          <div class="truncate text-sm font-semibold tracking-tight text-zinc-50">
            RTMP Relay
          </div>
          <div class="truncate text-[11px] text-zinc-400">{t('app.brandSubtitle')}</div>
        </div>
      </a>
      {#if isMobile}
        <button
          type="button"
          onclick={() => onclosemobile?.()}
          aria-label={t('app.closeMenu')}
          class="inline-flex h-10 w-10 shrink-0 cursor-pointer items-center justify-center rounded-lg text-zinc-400 transition-colors hover:bg-white/8 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
        >
          <Icon name="close" size={18} />
        </button>
      {/if}
    </div>

    <!-- Navigation -->
    <nav aria-label={t('app.mainNav')} class="flex-1 space-y-1 overflow-y-auto px-3 py-4">
      {#each visibleNav as item (item.path)}
        {const active = $derived(isActive(item.path))}
        <a
          href={item.path}
          onclick={(e) => go(item.path, e)}
          aria-current={active ? 'page' : undefined}
          class={`flex min-h-[42px] items-center gap-3 rounded-xl px-3 text-sm font-medium transition-colors duration-150 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 ${
            active
              ? 'border border-emerald-500/25 bg-emerald-500/10 text-emerald-200 shadow-[inset_0_1px_0_rgba(255,255,255,0.04)]'
              : 'border border-transparent text-zinc-300 hover:bg-white/5 hover:text-white'
          }`}
        >
          <Icon
            name={item.icon}
            size={18}
            class={active ? 'text-emerald-400' : 'text-zinc-400'}
          />
          <span class="truncate">{t(item.labelKey)}</span>
        </a>
      {/each}
    </nav>

    <!-- Bottom Status & User -->
    <div class="shrink-0 space-y-3 border-t border-white/8 p-3 pb-[max(0.75rem,env(safe-area-inset-bottom))]">
      <!-- WS status -->
      <div class={`flex items-center justify-between gap-2 rounded-xl border px-3 py-2 text-xs ${wsMeta.box}`}>
        <div class="flex min-w-0 items-center gap-2">
          <span class="relative inline-flex h-2 w-2 shrink-0 items-center justify-center" aria-hidden="true">
            {#if statsStore.status === 'connected'}
              <span class={`absolute inline-flex h-full w-full rounded-full ${wsMeta.dot} animate-live-ping`}></span>
            {/if}
            <span class={`relative inline-flex h-1.5 w-1.5 rounded-full ${wsMeta.dot}`}></span>
          </span>
          <span class="truncate font-medium">{wsMeta.label}</span>
        </div>
        {#if statsStore.status === 'reconnecting' || statsStore.status === 'disconnected'}
          <button
            type="button"
            onclick={() => statsStore.retryNow()}
            aria-label={t('app.wsReconnectAria')}
            title={t('app.wsReconnectNow')}
            class="inline-flex h-6 w-6 shrink-0 cursor-pointer items-center justify-center rounded-md text-current hover:bg-white/10 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
          >
            <Icon name="refresh" size={13} />
          </button>
        {:else}
          <Icon name={wsMeta.icon} size={14} class="opacity-80" />
        {/if}
      </div>

      <!-- Language Switcher -->
      <LanguageSwitcher fullWidth />

      <!-- Current User Chip -->
      {#if authStore.user}
        <div class="flex items-center justify-between gap-2 rounded-xl border border-white/8 bg-zinc-900/70 p-2.5">
          <div class="flex min-w-0 items-center gap-2.5">
            <div
              class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-white/10 bg-zinc-800 text-xs font-semibold text-zinc-200 uppercase"
            >
              {authStore.user.username.slice(0, 2)}
            </div>
            <div class="min-w-0">
              <div class="truncate text-sm font-medium text-zinc-100">
                {authStore.user.username}
              </div>
              <span
                class={`inline-flex items-center rounded px-1.5 py-0 text-[10px] font-medium ${
                  authStore.user.role === 'admin'
                    ? 'bg-emerald-500/15 text-emerald-300'
                    : 'bg-zinc-800 text-zinc-300'
                }`}
              >
                {authStore.user.role === 'admin' ? t('common.role.admin') : t('common.role.user')}
              </span>
            </div>
          </div>

          <button
            type="button"
            onclick={handleLogout}
            aria-label={t('app.logout')}
            title={t('app.logout')}
            class="inline-flex h-9 w-9 shrink-0 cursor-pointer items-center justify-center rounded-lg text-zinc-400 transition-colors hover:bg-white/8 hover:text-rose-300 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:h-10 max-sm:w-10"
          >
            <Icon name="logout" size={17} />
          </button>
        </div>
      {/if}
    </div>
  </div>
{/snippet}

<!-- Desktop fixed sidebar -->
<aside
  class="hidden lg:fixed lg:inset-y-0 lg:left-0 lg:z-30 lg:block lg:w-64 lg:border-r lg:border-white/8"
>
  {@render sidebarContent(false)}
</aside>

<!-- Mobile slide-over drawer -->
{#if mobileOpen}
  <div
    role="presentation"
    class="fixed inset-0 z-40 bg-black/70 backdrop-blur-xs lg:hidden"
    onclick={() => onclosemobile?.()}
  ></div>
  <aside
    aria-label={t('app.mobileNav')}
    class="fixed inset-y-0 left-0 z-50 w-72 max-w-[85vw] border-r border-white/10 shadow-2xl lg:hidden"
  >
    {@render sidebarContent(true)}
  </aside>
{/if}
