<script lang="ts">
  import { i18n, setLocale, t, type Locale } from '../i18n/index.svelte';
  import Icon from './Icon.svelte';

  let {
    fullWidth = false,
    class: className = ''
  }: {
    fullWidth?: boolean;
    class?: string;
  } = $props();

  const options = $derived<{ value: Locale; short: string; name: string }[]>([
    { value: 'zh-Hant', short: t('lang.zhHant.short'), name: t('lang.zhHant.name') },
    { value: 'en', short: t('lang.en.short'), name: t('lang.en.name') }
  ]);
</script>

<div
  role="group"
  aria-label={t('lang.switcherLabel')}
  class={`inline-flex items-center gap-1 rounded-xl border border-white/10 bg-zinc-900/80 p-1 ${
    fullWidth ? 'w-full justify-between' : ''
  } ${className}`}
>
  <span class="flex items-center pl-1.5 text-zinc-400" aria-hidden="true">
    <Icon name="globe" size={14} />
  </span>

  <div class={`flex items-center gap-0.5 ${fullWidth ? 'flex-1 justify-end' : ''}`}>
    {#each options as opt (opt.value)}
      {const active = $derived(i18n.locale === opt.value)}
      <button
        type="button"
        lang={opt.value}
        aria-label={opt.name}
        aria-pressed={active}
        title={opt.name}
        onclick={() => setLocale(opt.value)}
        class={`inline-flex min-h-[28px] cursor-pointer items-center justify-center rounded-lg border px-2.5 text-xs font-medium whitespace-nowrap transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:min-h-[34px] ${
          active
            ? 'border-emerald-500/35 bg-emerald-500/15 text-emerald-300'
            : 'border-transparent text-zinc-400 hover:bg-white/6 hover:text-zinc-100'
        } ${fullWidth ? 'flex-1' : ''}`}
      >
        {opt.short}
      </button>
    {/each}
  </div>
</div>
