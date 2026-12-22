<script lang="ts">
  import { PLATFORM_LABEL_MAP, type Platform } from '../types';

  let {
    platform,
    compact = false,
    class: className = ''
  }: {
    platform: Platform;
    compact?: boolean;
    class?: string;
  } = $props();

  const meta = $derived.by(() => {
    switch (platform) {
      case 'douyin':
        return {
          code: 'DY',
          bg: 'bg-cyan-500/10 text-cyan-200 border-cyan-500/25',
          dot: 'bg-cyan-300'
        };
      case 'bilibili':
        return {
          code: 'B',
          bg: 'bg-sky-500/12 text-sky-200 border-sky-500/25',
          dot: 'bg-sky-300'
        };
      case 'youtube':
        return {
          code: 'YT',
          bg: 'bg-rose-500/12 text-rose-200 border-rose-500/25',
          dot: 'bg-rose-400'
        };
      case 'twitch':
        return {
          code: 'TW',
          bg: 'bg-violet-500/12 text-violet-200 border-violet-500/25',
          dot: 'bg-violet-300'
        };
      default:
        return {
          code: 'RT',
          bg: 'bg-zinc-800/80 text-zinc-200 border-white/12',
          dot: 'bg-zinc-400'
        };
    }
  });
</script>

<span
  class={`inline-flex shrink-0 items-center gap-1.5 rounded-md border font-medium whitespace-nowrap ${
    compact ? 'px-1.5 py-0.5 text-[11px]' : 'px-2 py-0.5 text-xs'
  } ${meta.bg} ${className}`}
>
  <span class={`inline-block h-1.5 w-1.5 rounded-full ${meta.dot}`} aria-hidden="true"></span>
  {#if compact}
    <span class="font-mono-num">{meta.code}</span>
  {:else}
    <span>{PLATFORM_LABEL_MAP[platform] ?? platform}</span>
  {/if}
</span>
