<script lang="ts">
  import { copyTextToClipboard } from '../format';
  import { t } from '../i18n/index.svelte';
  import { toast } from '../stores/toast.svelte';
  import Icon from './Icon.svelte';

  let {
    value,
    label,
    copiedLabel,
    compact = false,
    variant = 'ghost',
    class: className = '',
    oncopy
  }: {
    value: string;
    label?: string;
    copiedLabel?: string;
    compact?: boolean;
    variant?: 'ghost' | 'subtle';
    class?: string;
    oncopy?: () => void;
  } = $props();

  const resolvedLabel = $derived(label ?? t('common.copy'));
  const resolvedCopiedLabel = $derived(copiedLabel ?? t('common.copied'));

  let copied = $state(false);
  let timer: ReturnType<typeof setTimeout> | null = null;

  async function handleCopy() {
    if (!value) return;
    const ok = await copyTextToClipboard(value);
    if (!ok) {
      toast.error(t('common.copyFailed'));
      return;
    }
    copied = true;
    oncopy?.();
    if (timer) clearTimeout(timer);
    timer = setTimeout(() => {
      copied = false;
      timer = null;
    }, 1500);
  }

  $effect(() => {
    return () => {
      if (timer) clearTimeout(timer);
    };
  });
</script>

<button
  type="button"
  onclick={handleCopy}
  aria-label={copied ? resolvedCopiedLabel : resolvedLabel}
  title={copied ? resolvedCopiedLabel : resolvedLabel}
  class={`inline-flex shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-lg text-xs font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 ${
    compact ? 'min-h-[34px] min-w-[34px] px-2 max-sm:min-h-[40px] max-sm:min-w-[40px]' : 'min-h-[34px] px-2.5 max-sm:min-h-[40px]'
  } ${
    copied
      ? 'border border-emerald-500/35 bg-emerald-500/12 text-emerald-300'
      : variant === 'subtle'
        ? 'border border-white/10 bg-zinc-800/80 text-zinc-200 hover:border-white/20 hover:bg-zinc-700/80'
        : 'border border-transparent text-zinc-300 hover:border-white/10 hover:bg-white/6 hover:text-white'
  } ${className}`}
>
  <Icon name={copied ? 'check' : 'copy'} size={14} />
  {#if !compact}
    <span>{copied ? resolvedCopiedLabel : resolvedLabel}</span>
  {/if}
</button>
