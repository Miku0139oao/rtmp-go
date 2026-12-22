<script lang="ts">
  let { size = 32, class: className = '' }: { size?: number; class?: string } = $props();
</script>

<svg
  xmlns="http://www.w3.org/2000/svg"
  width={size}
  height={size}
  viewBox="0 0 36 36"
  fill="none"
  aria-hidden="true"
  class={`shrink-0 ${className}`}
>
  <rect x="1" y="1" width="34" height="34" rx="9" fill="#121216" stroke="rgba(255,255,255,0.14)" />
  <path
    d="M11 18H16C18.8 18 19.6 10.5 23 10.5H25"
    stroke="#e4e4e7"
    stroke-width="1.75"
    stroke-linecap="round"
    stroke-opacity="0.85"
  />
  <path
    d="M11 18H25"
    stroke="#e4e4e7"
    stroke-width="1.75"
    stroke-linecap="round"
  />
  <path
    d="M11 18H16C18.8 18 19.6 25.5 23 25.5H25"
    stroke="#e4e4e7"
    stroke-width="1.75"
    stroke-linecap="round"
    stroke-opacity="0.85"
  />
  <circle cx="9.5" cy="18" r="3" fill="#38bdf8" />
  <circle cx="26.5" cy="10.5" r="2.4" fill="#10b981" />
  <circle cx="26.5" cy="18" r="2.4" fill="#10b981" />
  <circle cx="26.5" cy="25.5" r="2.4" fill="#c084fc" />
</svg>
