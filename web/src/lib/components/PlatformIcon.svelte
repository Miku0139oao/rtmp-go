<script lang="ts">
  import type { Platform } from '../types';

  let {
    platform,
    size = 16,
    colored = true,
    class: className = ''
  }: {
    platform: Platform;
    size?: number;
    colored?: boolean;
    class?: string;
  } = $props();

  const douyinPath =
    'M15.6 3h-3.1v12.25a2.6 2.6 0 1 1-1.9-2.5v-3.1a5.65 5.65 0 1 0 5 5.6V9.2a7.2 7.2 0 0 0 4.2 1.35V7.2A4.2 4.2 0 0 1 15.6 3Z';

  const youtubeOuter =
    'M21.58 7.19a2.75 2.75 0 0 0-1.94-1.95C17.93 4.78 12 4.78 12 4.78s-5.93 0-7.64.46A2.75 2.75 0 0 0 2.42 7.2 28.6 28.6 0 0 0 1.96 12a28.6 28.6 0 0 0 .46 4.81 2.75 2.75 0 0 0 1.94 1.95c1.71.46 7.64.46 7.64.46s5.93 0 7.64-.46a2.75 2.75 0 0 0 1.94-1.95c.46-1.71.46-4.81.46-4.81s0-3.1-.46-4.81Z';
  const youtubePlay = 'M10 15.15V8.85L15.45 12 10 15.15Z';

  const twitchOuter = 'M4.5 2 3 5.5V19h4.5v3l3-3H14l7-7V2H4.5Z';
  const twitchInner = 'M19.2 11.2 16.4 14H12l-2.5 2.5V14H5.8V3.8h13.4v7.4Z';
  const twitchEyes = 'M14.9 6.6h1.7v4.3h-1.7V6.6Zm-4.3 0h1.7v4.3h-1.7V6.6Z';

  const facebookF =
    'M15.893 14.89 16.336 12h-2.773v-1.876c0-.791.387-1.562 1.63-1.562h1.26v-2.46s-1.144-.195-2.238-.195c-2.285 0-3.777 1.384-3.777 3.89V12h-2.54v2.89h2.54v6.988a10 10 0 0 0 3.125 0v-6.987h2.33Z';
  const facebookMono =
    'M22 12c0-5.523-4.477-10-10-10S2 6.477 2 12c0 4.991 3.657 9.128 8.438 9.878v-6.987h-2.54V12h2.54V9.797c0-2.506 1.492-3.89 3.777-3.89 1.094 0 2.238.195 2.238.195v2.46h-1.26c-1.243 0-1.63.771-1.63 1.562V12h2.773l-.443 2.89h-2.33v6.988C18.343 21.128 22 16.991 22 12Z';

  const biliStroke = $derived(colored ? '#00AEEC' : 'currentColor');
  const linkColor = $derived(colored ? '#D4D4D8' : 'currentColor');
</script>

<svg
  xmlns="http://www.w3.org/2000/svg"
  width={size}
  height={size}
  viewBox="0 0 24 24"
  fill="none"
  aria-hidden="true"
  class={`shrink-0 ${className}`}
>
  {#if platform === 'douyin'}
    {#if colored}
      <path d={douyinPath} fill="#25F4EE" transform="translate(-0.85 -0.55)" />
      <path d={douyinPath} fill="#FE2C55" transform="translate(0.85 0.55)" />
      <path d={douyinPath} fill="#FFFFFF" />
    {:else}
      <path d={douyinPath} fill="currentColor" />
    {/if}
  {:else if platform === 'bilibili'}
    <path
      d="M7.5 3.6 10.4 6.6M16.5 3.6 13.6 6.6"
      stroke={biliStroke}
      stroke-width="2"
      stroke-linecap="round"
    />
    <rect
      x="3"
      y="6.8"
      width="18"
      height="12"
      rx="3.2"
      fill={colored ? 'rgba(0, 174, 236, 0.14)' : 'none'}
      stroke={biliStroke}
      stroke-width="2"
    />
    <rect x="7.6" y="10.8" width="2.2" height="4" rx="1.1" fill={biliStroke} />
    <rect x="14.2" y="10.8" width="2.2" height="4" rx="1.1" fill={biliStroke} />
    <path
      d="M8 19v1.5M16 19v1.5"
      stroke={biliStroke}
      stroke-width="2"
      stroke-linecap="round"
    />
  {:else if platform === 'youtube'}
    {#if colored}
      <path d={youtubeOuter} fill="#FF0033" />
      <path d={youtubePlay} fill="#FFFFFF" />
    {:else}
      <path d={`${youtubeOuter} ${youtubePlay}`} fill="currentColor" fill-rule="evenodd" clip-rule="evenodd" />
    {/if}
  {:else if platform === 'twitch'}
    {#if colored}
      <path d={twitchOuter} fill="#9146FF" />
      <path d={twitchInner} fill="#FFFFFF" />
      <path d={twitchEyes} fill="#9146FF" />
    {:else}
      <path
        d={`${twitchOuter} ${twitchInner} ${twitchEyes}`}
        fill="currentColor"
        fill-rule="evenodd"
        clip-rule="evenodd"
      />
    {/if}
  {:else if platform === 'facebook'}
    {#if colored}
      <circle cx="12" cy="12" r="10" fill="#1877F2" />
      <path d={facebookF} fill="#FFFFFF" />
    {:else}
      <path d={facebookMono} fill="currentColor" />
    {/if}
  {:else}
    <path
      d="M10.1 13.9a4.25 4.25 0 0 0 6.01 0l2.83-2.83a4.25 4.25 0 0 0-6.01-6.01l-1.41 1.41"
      stroke={linkColor}
      stroke-width="2.1"
      stroke-linecap="round"
      stroke-linejoin="round"
    />
    <path
      d="M13.9 10.1a4.25 4.25 0 0 0-6.01 0l-2.83 2.83a4.25 4.25 0 0 0 6.01 6.01l1.41-1.41"
      stroke={linkColor}
      stroke-width="2.1"
      stroke-linecap="round"
      stroke-linejoin="round"
    />
  {/if}
</svg>
