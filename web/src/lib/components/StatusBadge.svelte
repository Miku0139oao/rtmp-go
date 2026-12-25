<script lang="ts">
  import { getRelayStateMeta, type RelayState } from '../types';

  let {
    state: relayState,
    label: customLabel,
    description: customDescription,
    dotClass: customDotClass,
    badgeClass: customBadgeClass,
    showPulse = true,
    pulse: forcePulse,
    class: className = ''
  }: {
    state?: RelayState;
    label?: string;
    description?: string;
    dotClass?: string;
    badgeClass?: string;
    showPulse?: boolean;
    pulse?: boolean;
    class?: string;
  } = $props();

  const meta = $derived(
    relayState !== undefined
      ? getRelayStateMeta(relayState)
      : {
          label: customLabel ?? '',
          description: customDescription ?? '',
          dotClass: customDotClass ?? 'bg-zinc-400',
          badgeClass: customBadgeClass ?? 'bg-zinc-800/60 text-zinc-300 border-white/10'
        }
  );
  const resolvedLabel = $derived(customLabel ?? meta.label);
  const resolvedDescription = $derived(customDescription ?? meta.description);
  const resolvedDotClass = $derived(customDotClass ?? meta.dotClass);
  const resolvedBadgeClass = $derived(customBadgeClass ?? meta.badgeClass);
  const shouldPulse = $derived(
    forcePulse !== undefined
      ? showPulse && forcePulse
      : showPulse &&
          (relayState === 'connected' || relayState === 'connecting' || relayState === 'reconnecting')
  );
</script>

<span
  title={resolvedDescription || undefined}
  class={`inline-flex shrink-0 items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-xs font-medium whitespace-nowrap ${resolvedBadgeClass} ${className}`}
>
  <span class="relative inline-flex h-2 w-2 shrink-0 items-center justify-center" aria-hidden="true">
    {#if shouldPulse}
      <span class={`absolute inline-flex h-full w-full rounded-full ${resolvedDotClass} animate-live-ping`}></span>
    {/if}
    <span class={`relative inline-flex h-1.5 w-1.5 rounded-full ${resolvedDotClass}`}></span>
  </span>
  <span>{resolvedLabel}</span>
</span>
