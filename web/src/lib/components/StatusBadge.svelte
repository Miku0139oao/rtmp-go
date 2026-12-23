<script lang="ts">
  import { getRelayStateMeta, type RelayState } from '../types';

  let {
    state: relayState,
    showPulse = true,
    class: className = ''
  }: {
    state: RelayState;
    showPulse?: boolean;
    class?: string;
  } = $props();

  const meta = $derived(getRelayStateMeta(relayState));
  const shouldPulse = $derived(
    showPulse && (relayState === 'connected' || relayState === 'connecting' || relayState === 'reconnecting')
  );
</script>

<span
  title={meta.description}
  class={`inline-flex shrink-0 items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-xs font-medium whitespace-nowrap ${meta.badgeClass} ${className}`}
>
  <span class="relative inline-flex h-2 w-2 shrink-0 items-center justify-center" aria-hidden="true">
    {#if shouldPulse}
      <span class={`absolute inline-flex h-full w-full rounded-full ${meta.dotClass} animate-live-ping`}></span>
    {/if}
    <span class={`relative inline-flex h-1.5 w-1.5 rounded-full ${meta.dotClass}`}></span>
  </span>
  <span>{meta.label}</span>
</span>
