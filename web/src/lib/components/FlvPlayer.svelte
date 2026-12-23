<script lang="ts">
  import mpegts from 'mpegts.js';
  import { buildFlvPreviewUrl, maskSecret } from '../format';
  import { t } from '../i18n/index.svelte';
  import Icon from './Icon.svelte';

  type PlayerErrorState =
    | { kind: 'mseUnsupported' }
    | { kind: 'streamEnded' }
    | { kind: 'h265Unsupported' }
    | { kind: 'httpInvalid' }
    | { kind: 'networkError' }
    | { kind: 'mediaError' }
    | { kind: 'playbackFailed'; detail: string }
    | { kind: 'initFailed'; raw?: string };

  let {
    app,
    streamKey,
    videoCodec = ''
  }: {
    app: string;
    streamKey: string;
    videoCodec?: string;
  } = $props();

  let videoEl = $state<HTMLVideoElement | null>(null);
  let status = $state<'loading' | 'playing' | 'error'>('loading');
  let errorState = $state<PlayerErrorState | null>(null);
  let retryCount = $state(0);

  const errorMessage = $derived.by(() => {
    if (!errorState) return null;
    switch (errorState.kind) {
      case 'mseUnsupported':
        return t('player.mseUnsupported');
      case 'streamEnded':
        return t('player.streamEnded');
      case 'h265Unsupported':
        return t('player.h265Unsupported');
      case 'httpInvalid':
        return t('player.httpInvalid');
      case 'networkError':
        return t('player.networkError');
      case 'mediaError':
        return t('player.mediaError');
      case 'playbackFailed':
        return t('player.playbackFailed', { detail: errorState.detail });
      case 'initFailed':
        return errorState.raw || t('player.initFailed');
    }
  });

  const previewUrl = $derived(buildFlvPreviewUrl(app, streamKey));
  const displayPreviewUrl = $derived(
    `${typeof window !== 'undefined' && window.location?.origin ? window.location.origin : ''}/live/${encodeURIComponent(app)}/${maskSecret(streamKey)}.flv`
  );

  function destroyPlayer(player: mpegts.Player | null, video: HTMLVideoElement | null) {
    if (player) {
      try {
        player.pause();
        player.unload();
        player.detachMediaElement();
        player.destroy();
      } catch {
        // Ignore teardown errors when element is already unmounted
      }
    }
    if (video) {
      try {
        video.pause();
        video.removeAttribute('src');
        video.load();
      } catch {
        // Ignore reset errors
      }
    }
  }

  $effect(() => {
    const el = videoEl;
    const url = previewUrl;
    void retryCount;

    if (!el) return;

    status = 'loading';
    errorState = null;

    if (!mpegts.isSupported()) {
      status = 'error';
      errorState = { kind: 'mseUnsupported' };
      return;
    }

    let disposed = false;
    let player: mpegts.Player | null = null;

    const handlePlaying = () => {
      if (!disposed) {
        status = 'playing';
        errorState = null;
      }
    };

    const handleWaiting = () => {
      if (!disposed && status !== 'error') {
        status = 'loading';
      }
    };

    // Fired when the live stream ends (publisher stops or the server closes
    // the HTTP-FLV response); surface it instead of hanging in "loading".
    const handleEnded = () => {
      if (disposed || status === 'error') return;
      status = 'error';
      errorState = { kind: 'streamEnded' };
    };

    el.addEventListener('playing', handlePlaying);
    el.addEventListener('canplay', handlePlaying);
    el.addEventListener('waiting', handleWaiting);
    el.addEventListener('ended', handleEnded);

    try {
      player = mpegts.createPlayer(
        {
          type: 'flv',
          isLive: true,
          url
        },
        {
          enableWorker: true,
          liveBufferLatencyChasing: true
        }
      );

      player.on(mpegts.Events.ERROR, (errorType: string, errorDetail: string) => {
        if (disposed) return;
        status = 'error';
        if (videoCodec === 'H.265') {
          errorState = { kind: 'h265Unsupported' };
        } else if (errorDetail === 'HttpStatusCodeInvalid') {
          errorState = { kind: 'httpInvalid' };
        } else if (errorType === 'NetworkError') {
          errorState = { kind: 'networkError' };
        } else if (errorType === 'MediaError') {
          errorState = { kind: 'mediaError' };
        } else {
          errorState = { kind: 'playbackFailed', detail: errorDetail || errorType };
        }
      });

      player.on(mpegts.Events.LOADING_COMPLETE, handleEnded);

      player.attachMediaElement(el);
      player.load();
      const playPromise = player.play();
      if (playPromise && typeof playPromise.catch === 'function') {
        playPromise.catch(() => {
          // Autoplay may be blocked in some browsers; user can press play manually
        });
      }
    } catch (err) {
      status = 'error';
      errorState = {
        kind: 'initFailed',
        raw: err instanceof Error && err.message ? err.message : undefined
      };
    }

    return () => {
      disposed = true;
      el.removeEventListener('playing', handlePlaying);
      el.removeEventListener('canplay', handlePlaying);
      el.removeEventListener('waiting', handleWaiting);
      el.removeEventListener('ended', handleEnded);
      destroyPlayer(player, el);
      player = null;
    };
  });

  function retry() {
    retryCount += 1;
  }
</script>

<div class="flex flex-col gap-3">
  <div class="relative aspect-video w-full overflow-hidden rounded-xl border border-white/10 bg-black">
    <!-- svelte-ignore a11y_media_has_caption -->
    <video
      bind:this={videoEl}
      controls
      autoplay
      muted
      playsinline
      class="h-full w-full bg-black object-contain"
    ></video>

    {#if status === 'loading'}
      <div
        class="pointer-events-none absolute inset-0 flex flex-col items-center justify-center gap-2.5 bg-zinc-950/65 backdrop-blur-[2px]"
      >
        <Icon name="spinner" size={26} class="text-emerald-400" />
        <p class="text-sm font-medium text-zinc-200">{t('player.loading')}</p>
        <p class="font-mono-num text-xs text-zinc-400">{app}/{maskSecret(streamKey)}.flv</p>
      </div>
    {/if}

    {#if status === 'error'}
      <div
        class="absolute inset-0 flex flex-col items-center justify-center gap-3 bg-zinc-950/92 px-6 text-center"
      >
        <div
          class="flex h-11 w-11 items-center justify-center rounded-xl border border-rose-500/30 bg-rose-500/12 text-rose-300"
        >
          <Icon name="alert" size={22} />
        </div>
        <div class="max-w-md">
          <p class="text-sm font-medium text-zinc-100">{t('player.errorTitle')}</p>
          <p class="mt-1 text-xs leading-relaxed text-zinc-400">{errorMessage}</p>
        </div>
        <button
          type="button"
          onclick={retry}
          class="inline-flex min-h-[40px] cursor-pointer items-center gap-1.5 rounded-xl border border-white/12 bg-zinc-800 px-4 text-xs font-medium text-zinc-100 transition-colors hover:border-white/25 hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
        >
          <Icon name="refresh" size={14} />
          <span>{t('player.reconnect')}</span>
        </button>
      </div>
    {/if}
  </div>

  <div class="flex flex-col gap-1.5 text-xs text-zinc-400 sm:flex-row sm:items-center sm:justify-between">
    <div class="flex min-w-0 items-start gap-2 sm:items-center">
      <span class="shrink-0 rounded bg-zinc-800/90 px-1.5 py-0.5 font-mono-num text-[11px] text-zinc-300">
        HTTP-FLV
      </span>
      <span class="font-mono-num min-w-0 break-all text-zinc-300">{displayPreviewUrl}</span>
    </div>
    <span class="shrink-0 text-zinc-400">{t('player.mutedNote')}</span>
  </div>
</div>
