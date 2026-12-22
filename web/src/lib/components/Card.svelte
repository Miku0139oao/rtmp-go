<script lang="ts">
  import type { Snippet } from 'svelte';

  let {
    class: className = '',
    padding = 'p-5',
    interactive = false,
    children
  }: {
    class?: string;
    padding?: string;
    interactive?: boolean;
    children: Snippet;
  } = $props();
</script>

<div
  class={`console-card rounded-2xl ${interactive ? 'console-card-interactive' : ''} ${padding} ${className}`}
>
  {@render children()}
</div>
