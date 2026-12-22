<script lang="ts">
  import mpegts from 'mpegts.js';
  import { buildFlvPreviewUrl, maskSecret } from '../format';
  import Icon from './Icon.svelte';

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
  let errorMessage = $state<string | null>(null);
  let retryCount = $state(0);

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
    errorMessage = null;

    if (!mpegts.isSupported()) {
      status = 'error';
      errorMessage = '目前瀏覽器不支援 MSE / HTTP-FLV 即時播放，請改用新版 Chrome、Edge 或 Firefox。';
      return;
    }

    let disposed = false;
    let player: mpegts.Player | null = null;

    const handlePlaying = () => {
      if (!disposed) {
        status = 'playing';
        errorMessage = null;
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
      errorMessage = '直播已結束或串流已中斷，請稍後重新連線。';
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
          errorMessage = '此串流為 H.265，部分瀏覽器不支援直接預覽。';
        } else if (errorDetail === 'HttpStatusCodeInvalid') {
          errorMessage = '無法讀取串流（可能已下播或登入憑證已失效）。';
        } else if (errorType === 'NetworkError') {
          errorMessage = 'HTTP-FLV 連線中斷或無法連線至串流來源。';
        } else if (errorType === 'MediaError') {
          errorMessage = '影片解碼失敗，請確認推流編碼是否為 H.264 / AAC。';
        } else {
          errorMessage = `預覽播放失敗（${errorDetail || errorType}）。`;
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
      errorMessage = err instanceof Error ? err.message : '播放器初始化失敗';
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
        <p class="text-sm font-medium text-zinc-200">正在載入 HTTP-FLV 預覽串流…</p>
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
          <p class="text-sm font-medium text-zinc-100">無法播放即時預覽</p>
          <p class="mt-1 text-xs leading-relaxed text-zinc-400">{errorMessage}</p>
        </div>
        <button
          type="button"
          onclick={retry}
          class="inline-flex min-h-[40px] cursor-pointer items-center gap-1.5 rounded-xl border border-white/12 bg-zinc-800 px-4 text-xs font-medium text-zinc-100 transition-colors hover:border-white/25 hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
        >
          <Icon name="refresh" size={14} />
          <span>重新連線</span>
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
    <span class="shrink-0 text-zinc-400">預設靜音自動播放，關閉視窗即自動釋放連線</span>
  </div>
</div>
