<script lang="ts">
  import { t } from '../i18n/index.svelte';
  import { toast } from '../stores/toast.svelte';
  import Icon, { type IconName } from './Icon.svelte';

  function toneStyle(tone: string): { box: string; icon: IconName; iconColor: string } {
    switch (tone) {
      case 'success':
        return {
          box: 'border-emerald-500/30 bg-zinc-950/95 text-zinc-100 shadow-emerald-950/30',
          icon: 'check',
          iconColor: 'text-emerald-400'
        };
      case 'error':
        return {
          box: 'border-rose-500/35 bg-zinc-950/95 text-zinc-100 shadow-rose-950/30',
          icon: 'alert',
          iconColor: 'text-rose-400'
        };
      case 'warning':
        return {
          box: 'border-amber-500/35 bg-zinc-950/95 text-zinc-100 shadow-amber-950/30',
          icon: 'alert',
          iconColor: 'text-amber-400'
        };
      default:
        return {
          box: 'border-white/15 bg-zinc-950/95 text-zinc-100 shadow-black/40',
          icon: 'info',
          iconColor: 'text-sky-400'
        };
    }
  }
</script>

<div
  aria-live="polite"
  aria-atomic="false"
  class="pointer-events-none fixed right-4 bottom-[max(1rem,env(safe-area-inset-bottom))] z-60 flex w-[calc(100vw-2rem)] max-w-sm flex-col gap-2.5 sm:right-6 sm:bottom-6"
>
  {#each toast.items as item (item.id)}
    {const style = $derived(toneStyle(item.tone))}
    <div
      role={item.tone === 'error' ? 'alert' : 'status'}
      class={`animate-toast-in pointer-events-auto flex items-start gap-3 rounded-xl border px-4 py-3 shadow-xl backdrop-blur-md ${style.box}`}
    >
      <Icon name={style.icon} size={17} class={`mt-0.5 ${style.iconColor}`} />
      <p class="min-w-0 flex-1 text-sm leading-snug text-zinc-100">{item.message}</p>
      <button
        type="button"
        onclick={() => toast.dismiss(item.id)}
        aria-label={t('common.closeNotification')}
        class="inline-flex h-6 w-6 shrink-0 cursor-pointer items-center justify-center rounded-md text-zinc-400 transition-colors hover:bg-white/8 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:h-8 max-sm:w-8"
      >
        <Icon name="close" size={14} />
      </button>
    </div>
  {/each}
</div>
