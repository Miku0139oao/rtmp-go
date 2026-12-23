<script lang="ts">
  import { t } from '../i18n/index.svelte';
  import Icon from './Icon.svelte';
  import Modal from './Modal.svelte';

  let {
    open,
    title,
    message,
    confirmLabel,
    cancelLabel,
    tone = 'danger',
    busy = false,
    onconfirm,
    oncancel
  }: {
    open: boolean;
    title: string;
    message: string;
    confirmLabel?: string;
    cancelLabel?: string;
    tone?: 'danger' | 'warning';
    busy?: boolean;
    onconfirm: () => void;
    oncancel: () => void;
  } = $props();

  const resolvedConfirmLabel = $derived(confirmLabel ?? t('common.confirm'));
  const resolvedCancelLabel = $derived(cancelLabel ?? t('common.cancel'));
</script>

<Modal
  {open}
  {title}
  size="sm"
  dismissible={!busy}
  onclose={oncancel}
>
  <div class="flex items-start gap-3.5">
    <div
      class={`flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border ${
        tone === 'danger'
          ? 'border-rose-500/30 bg-rose-500/12 text-rose-300'
          : 'border-amber-500/30 bg-amber-500/12 text-amber-300'
      }`}
    >
      <Icon name="alert" size={20} />
    </div>
    <p class="pt-0.5 text-sm leading-relaxed text-zinc-300">{message}</p>
  </div>

  {#snippet footer()}
    <button
      type="button"
      disabled={busy}
      onclick={oncancel}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-50"
    >
      {resolvedCancelLabel}
    </button>
    <button
      type="button"
      data-autofocus
      disabled={busy}
      onclick={onconfirm}
      class={`inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-2 rounded-xl px-4 text-sm font-medium text-white transition-colors focus-visible:outline-none focus-visible:ring-2 disabled:cursor-not-allowed disabled:opacity-60 ${
        tone === 'danger'
          ? 'bg-rose-600 hover:bg-rose-500 focus-visible:ring-rose-400'
          : 'bg-amber-600 hover:bg-amber-500 focus-visible:ring-amber-400'
      }`}
    >
      {#if busy}
        <Icon name="spinner" size={16} />
      {/if}
      <span>{resolvedConfirmLabel}</span>
    </button>
  {/snippet}
</Modal>
