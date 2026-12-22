<script lang="ts">
  import { PLATFORM_LABEL_MAP, type Platform } from '../types';
  import PlatformIcon from './PlatformIcon.svelte';

  let {
    platform,
    compact = false,
    class: className = ''
  }: {
    platform: Platform;
    compact?: boolean;
    class?: string;
  } = $props();

  const label = $derived(PLATFORM_LABEL_MAP[platform] ?? platform);

  const badgeTone = $derived.by(() => {
    switch (platform) {
      case 'douyin':
        return 'bg-gradient-to-r from-cyan-500/12 to-rose-500/12 text-zinc-100 border-cyan-400/25';
      case 'bilibili':
        return 'bg-sky-500/12 text-sky-200 border-sky-400/25';
      case 'youtube':
        return 'bg-rose-500/12 text-rose-200 border-rose-500/25';
      case 'twitch':
        return 'bg-violet-500/12 text-violet-200 border-violet-400/25';
      case 'facebook':
        return 'bg-blue-500/12 text-blue-200 border-blue-400/25';
      default:
        return 'bg-zinc-800/80 text-zinc-200 border-white/12';
    }
  });
</script>

<span
  role={compact ? 'img' : undefined}
  aria-label={compact ? label : undefined}
  title={compact ? label : undefined}
  class={`inline-flex shrink-0 items-center justify-center rounded-md border font-medium whitespace-nowrap ${
    compact ? 'h-5.5 w-5.5' : 'gap-1.5 px-2 py-0.5 text-xs'
  } ${badgeTone} ${className}`}
>
  <PlatformIcon {platform} size={compact ? 14 : 15} colored />
  {#if !compact}
    <span>{label}</span>
  {/if}
</span>
