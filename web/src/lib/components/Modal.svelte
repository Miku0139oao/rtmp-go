<script lang="ts">
  import { tick, type Snippet } from 'svelte';
  import { t } from '../i18n/index.svelte';
  import Icon from './Icon.svelte';

  let {
    open,
    title,
    description,
    size = 'md',
    dismissible = true,
    onclose,
    children,
    footer
  }: {
    open: boolean;
    title: string;
    description?: string;
    size?: 'sm' | 'md' | 'lg' | 'xl';
    dismissible?: boolean;
    onclose: () => void;
    children: Snippet;
    footer?: Snippet;
  } = $props();

  let dialogEl = $state<HTMLDivElement | null>(null);
  let previousFocus: HTMLElement | null = null;
  const titleId = `modal-title-${Math.random().toString(36).slice(2, 9)}`;
  const descId = `modal-desc-${Math.random().toString(36).slice(2, 9)}`;

  const maxWidthClass = $derived(
    size === 'sm'
      ? 'max-w-md'
      : size === 'lg'
        ? 'max-w-2xl'
        : size === 'xl'
          ? 'max-w-4xl'
          : 'max-w-lg'
  );

  function handleKeydown(event: KeyboardEvent) {
    if (!open) return;
    if (event.key === 'Escape' && dismissible) {
      event.stopPropagation();
      onclose();
    }
  }

  function handleBackdropClick(event: MouseEvent) {
    if (event.target === event.currentTarget && dismissible) {
      onclose();
    }
  }

  $effect(() => {
    if (!open) return;

    previousFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const prevOverflow = document.body.style.overflow;
    const currentLocks = Number(document.body.dataset.modalLocks ?? '0');
    document.body.dataset.modalLocks = String(currentLocks + 1);
    document.body.style.overflow = 'hidden';

    tick().then(() => {
      if (!dialogEl) return;
      const target =
        dialogEl.querySelector<HTMLElement>('[data-autofocus]') ??
        dialogEl.querySelector<HTMLElement>(
          'input:not([disabled]), select:not([disabled]), textarea:not([disabled]), button:not([disabled]):not([data-modal-close])'
        ) ??
        dialogEl;
      target.focus({ preventScroll: true });
    });

    return () => {
      const locks = Math.max(0, Number(document.body.dataset.modalLocks ?? '1') - 1);
      if (locks === 0) {
        delete document.body.dataset.modalLocks;
        document.body.style.overflow = prevOverflow === 'hidden' ? '' : prevOverflow;
      } else {
        document.body.dataset.modalLocks = String(locks);
      }
      if (previousFocus && previousFocus.isConnected) {
        previousFocus.focus({ preventScroll: true });
      }
    };
  });
</script>

<svelte:window onkeydown={handleKeydown} />

{#if open}
  <div
    role="presentation"
    class="fixed inset-0 z-50 flex items-center justify-center overflow-y-auto bg-black/75 p-4 backdrop-blur-sm max-sm:items-end max-sm:p-2"
    onclick={handleBackdropClick}
  >
    <div
      bind:this={dialogEl}
      role="dialog"
      aria-modal="true"
      aria-labelledby={titleId}
      aria-describedby={description ? descId : undefined}
      tabindex="-1"
      class={`animate-modal-in relative flex max-h-[92vh] w-full flex-col overflow-hidden rounded-2xl border border-white/12 bg-zinc-950/95 shadow-2xl shadow-black/60 focus:outline-none ${maxWidthClass}`}
    >
      <div
        class="flex items-start justify-between gap-4 border-b border-white/8 px-5 py-4 sm:px-6"
      >
        <div class="min-w-0">
          <h2 id={titleId} class="text-base font-semibold tracking-tight text-zinc-50 sm:text-lg">
            {title}
          </h2>
          {#if description}
            <p id={descId} class="mt-1 text-xs leading-relaxed text-zinc-400 sm:text-sm">
              {description}
            </p>
          {/if}
        </div>
        {#if dismissible}
          <button
            type="button"
            data-modal-close
            onclick={onclose}
            aria-label={t('common.closeWindow')}
            class="inline-flex h-9 w-9 shrink-0 cursor-pointer items-center justify-center rounded-lg border border-transparent text-zinc-400 transition-colors hover:border-white/10 hover:bg-white/6 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:h-10 max-sm:w-10"
          >
            <Icon name="close" size={18} />
          </button>
        {/if}
      </div>

      <div class="overflow-y-auto px-5 py-4 sm:px-6 sm:py-5">
        {@render children()}
      </div>

      {#if footer}
        <div
          class="flex flex-wrap items-center justify-end gap-2.5 border-t border-white/8 bg-zinc-900/50 px-5 py-3.5 max-sm:pb-[max(0.875rem,env(safe-area-inset-bottom))] max-sm:[&>button]:flex-1 sm:px-6"
        >
          {@render footer()}
        </div>
      {/if}
    </div>
  </div>
{/if}
