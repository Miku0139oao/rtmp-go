<script lang="ts">
  import { t } from '../i18n/index.svelte';
  import { toast } from '../stores/toast.svelte';
  import Icon, { type IconName } from './Icon.svelte';

  function toneStyle(tone: string): {
    box: string;
    icon: IconName;
    iconColor: string;
    actionBtn: string;
  } {
    switch (tone) {
      case 'success':
        return {
          box: 'border-emerald-500/30 bg-zinc-950/95 text-zinc-100 shadow-emerald-950/30',
          icon: 'check',
          iconColor: 'text-emerald-400',
          actionBtn:
            'border-emerald-400/35 bg-emerald-500/12 text-emerald-200 hover:bg-emerald-500/22 focus-visible:ring-emerald-400/70'
        };
      case 'error':
        return {
          box: 'border-rose-500/35 bg-zinc-950/95 text-zinc-100 shadow-rose-950/30',
          icon: 'alert',
          iconColor: 'text-rose-400',
          actionBtn:
            'border-rose-400/35 bg-rose-500/12 text-rose-100 hover:bg-rose-500/22 focus-visible:ring-rose-400/70'
        };
      case 'warning':
        return {
          box: 'border-amber-500/35 bg-zinc-950/95 text-zinc-100 shadow-amber-950/30',
          icon: 'alert',
          iconColor: 'text-amber-400',
          actionBtn:
            'border-amber-400/35 bg-amber-500/12 text-amber-100 hover:bg-amber-500/22 focus-visible:ring-amber-400/70'
        };
      default:
        return {
          box: 'border-white/15 bg-zinc-950/95 text-zinc-100 shadow-black/40',
          icon: 'info',
          iconColor: 'text-sky-400',
          actionBtn:
            'border-sky-400/35 bg-sky-500/12 text-sky-100 hover:bg-sky-500/22 focus-visible:ring-sky-400/70'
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
    {const actionRunning = $derived(toast.isRunningAction(item.id))}
    <div
      role={item.tone === 'error' ? 'alert' : 'status'}
      onmouseenter={() => toast.pause(item.id)}
      onmouseleave={() => toast.resume(item.id)}
      onfocusin={(e) => {
        const prev = e.relatedTarget;
        if (prev instanceof Node && e.currentTarget.contains(prev)) return;
        toast.pause(item.id);
      }}
      onfocusout={(e) => {
        const next = e.relatedTarget;
        if (next instanceof Node && e.currentTarget.contains(next)) return;
        toast.resume(item.id);
      }}
      class={`animate-toast-in pointer-events-auto flex items-start gap-3 rounded-xl border px-4 py-3 shadow-xl backdrop-blur-md ${style.box}`}
    >
      <Icon name={style.icon} size={17} class={`mt-0.5 shrink-0 ${style.iconColor}`} />
      <div class="flex min-w-0 flex-1 flex-wrap items-center justify-between gap-x-3 gap-y-2">
        <p class="min-w-0 break-words text-sm leading-snug text-zinc-100">{item.message}</p>
        {#if item.action}
          <button
            type="button"
            disabled={actionRunning}
            onclick={() => void toast.runAction(item.id)}
            class={`inline-flex min-h-[32px] shrink-0 cursor-pointer items-center gap-1.5 rounded-lg border px-2.5 text-xs font-medium whitespace-nowrap transition-colors focus-visible:outline-none focus-visible:ring-2 disabled:cursor-not-allowed disabled:opacity-60 max-sm:min-h-[36px] ${style.actionBtn}`}
          >
            {#if actionRunning}
              <Icon name="spinner" size={12} />
            {/if}
            <span>{item.action.label}</span>
          </button>
        {/if}
      </div>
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
