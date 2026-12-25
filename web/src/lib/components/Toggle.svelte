<script lang="ts">
  let {
    checked,
    disabled = false,
    loading = false,
    label,
    id,
    size = 'md',
    ariaDescribedby,
    onchange
  }: {
    checked: boolean;
    disabled?: boolean;
    loading?: boolean;
    label: string;
    id?: string;
    size?: 'sm' | 'md';
    ariaDescribedby?: string;
    onchange: (next: boolean) => void;
  } = $props();

  const trackClass = $derived(size === 'sm' ? 'h-5 w-9' : 'h-6 w-11');
  const thumbClass = $derived(
    size === 'sm'
      ? checked
        ? 'h-3.5 w-3.5 translate-x-4.5'
        : 'h-3.5 w-3.5 translate-x-0.5'
      : checked
        ? 'h-4.5 w-4.5 translate-x-5.5'
        : 'h-4.5 w-4.5 translate-x-0.5'
  );
</script>

<button
  {id}
  type="button"
  role="switch"
  aria-checked={checked}
  aria-label={label}
  aria-describedby={ariaDescribedby}
  disabled={disabled || loading}
  onclick={() => onchange(!checked)}
  class={`relative inline-flex shrink-0 cursor-pointer items-center rounded-full border transition-colors duration-150 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 focus-visible:ring-offset-2 focus-visible:ring-offset-zinc-950 disabled:cursor-not-allowed disabled:opacity-50 ${trackClass} ${
    checked
      ? 'border-emerald-400/40 bg-emerald-500/90'
      : 'border-white/15 bg-zinc-800 hover:bg-zinc-700/80'
  }`}
>
  <span
    class={`pointer-events-none inline-flex items-center justify-center rounded-full bg-white shadow-sm transition-transform duration-150 ${thumbClass}`}
  >
    {#if loading}
      <span
        class="h-2.5 w-2.5 animate-spin rounded-full border-[1.5px] border-zinc-400 border-t-zinc-900"
      ></span>
    {/if}
  </span>
</button>
