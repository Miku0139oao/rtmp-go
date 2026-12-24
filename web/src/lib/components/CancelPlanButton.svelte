<script lang="ts">
  import { t } from '../i18n/index.svelte';
  import Icon from './Icon.svelte';

  let {
    busy = false,
    disabled = false,
    ariaLabel,
    onclick,
    mobile = 'full',
    describedBy,
    class: className = ''
  }: {
    busy?: boolean;
    disabled?: boolean;
    ariaLabel: string;
    onclick: () => void;
    mobile?: 'full' | 'grow';
    describedBy?: string;
    class?: string;
  } = $props();
</script>

<button
  type="button"
  aria-disabled={busy || disabled}
  aria-label={busy ? t('plan.cancelling') : ariaLabel}
  aria-describedby={describedBy}
  onclick={() => {
    if (busy || disabled) return;
    onclick();
  }}
  class={`inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-amber-400/35 bg-amber-500/15 px-3.5 text-xs font-medium whitespace-nowrap text-amber-100 transition-colors hover:border-amber-300/55 hover:bg-amber-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-amber-400/70 aria-disabled:cursor-not-allowed aria-disabled:opacity-55 aria-disabled:hover:border-amber-400/35 aria-disabled:hover:bg-amber-500/15 ${
    mobile === 'full' ? 'shrink-0 max-sm:w-full' : 'max-sm:flex-1'
  } ${className}`}
>
  <Icon name={busy ? 'spinner' : 'close'} size={14} />
  <span>{busy ? t('plan.cancelling') : t('plan.cancelButton')}</span>
</button>
