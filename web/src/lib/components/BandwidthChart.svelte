<script lang="ts">
  import { formatShortTime } from '../format';
  import { t } from '../i18n/index.svelte';
  import type { BandwidthSample } from '../types';
  import Icon from './Icon.svelte';

  let {
    samples,
    connected = false
  }: {
    samples: BandwidthSample[];
    connected?: boolean;
  } = $props();

  let containerEl = $state<HTMLDivElement | null>(null);
  let width = $state(720);
  const height = 248;
  const padLeft = 54;
  const padRight = 16;
  const padTop = 18;
  const padBottom = 30;

  let hoveredIndex = $state<number | null>(null);

  $effect(() => {
    if (!containerEl) return;
    const updateSize = () => {
      if (!containerEl) return;
      const next = Math.max(280, Math.floor(containerEl.clientWidth));
      if (next !== width) width = next;
    };
    updateSize();
    const ro = new ResizeObserver(updateSize);
    ro.observe(containerEl);
    return () => ro.disconnect();
  });

  const innerWidth = $derived(Math.max(100, width - padLeft - padRight));
  const innerHeight = $derived(height - padTop - padBottom);

  const yMax = $derived.by(() => {
    let maxVal = 1;
    for (const s of samples) {
      if (s.inboundMbps > maxVal) maxVal = s.inboundMbps;
      if (s.outboundMbps > maxVal) maxVal = s.outboundMbps;
    }
    const padded = maxVal * 1.18;
    if (padded <= 1) return 1;
    if (padded <= 2) return 2;
    if (padded <= 5) return Math.ceil(padded);
    if (padded <= 10) return Math.ceil(padded / 2) * 2;
    if (padded <= 25) return Math.ceil(padded / 5) * 5;
    if (padded <= 100) return Math.ceil(padded / 10) * 10;
    return Math.ceil(padded / 25) * 25;
  });

  const yTicks = $derived.by(() => {
    const steps = 4;
    const ticks: number[] = [];
    for (let i = 0; i <= steps; i++) {
      ticks.push((yMax * i) / steps);
    }
    return ticks;
  });

  function mapY(value: number): number {
    const clamped = Math.max(0, Math.min(yMax, value));
    return padTop + innerHeight - (clamped / yMax) * innerHeight;
  }

  const timeRange = $derived.by(() => {
    if (samples.length === 0) {
      const now = Date.now();
      return { start: now - 60_000, end: now };
    }
    const last = samples[samples.length - 1].timestamp;
    const first = samples[0].timestamp;
    const span = Math.max(last - first, 60_000);
    return { start: last - span, end: last };
  });

  function mapX(ts: number): number {
    const span = Math.max(1, timeRange.end - timeRange.start);
    return padLeft + ((ts - timeRange.start) / span) * innerWidth;
  }

  const points = $derived(
    samples.map((s) => ({
      x: mapX(s.timestamp),
      yIn: mapY(s.inboundMbps),
      yOut: mapY(s.outboundMbps),
      sample: s
    }))
  );

  function buildLinePath(pts: { x: number; y: number }[]): string {
    if (pts.length === 0) return '';
    if (pts.length === 1) return `M ${pts[0].x.toFixed(1)} ${pts[0].y.toFixed(1)}`;
    let d = `M ${pts[0].x.toFixed(1)} ${pts[0].y.toFixed(1)}`;
    for (let i = 0; i < pts.length - 1; i++) {
      const p0 = pts[i];
      const p1 = pts[i + 1];
      const midX = (p0.x + p1.x) / 2;
      d += ` C ${midX.toFixed(1)} ${p0.y.toFixed(1)}, ${midX.toFixed(1)} ${p1.y.toFixed(1)}, ${p1.x.toFixed(1)} ${p1.y.toFixed(1)}`;
    }
    return d;
  }

  function buildAreaPath(linePath: string, pts: { x: number; y: number }[]): string {
    if (!linePath || pts.length === 0) return '';
    const baseY = (padTop + innerHeight).toFixed(1);
    const firstX = pts[0].x.toFixed(1);
    const lastX = pts[pts.length - 1].x.toFixed(1);
    return `${linePath} L ${lastX} ${baseY} L ${firstX} ${baseY} Z`;
  }

  const inboundLine = $derived(buildLinePath(points.map((p) => ({ x: p.x, y: p.yIn }))));
  const inboundArea = $derived(buildAreaPath(inboundLine, points.map((p) => ({ x: p.x, y: p.yIn }))));
  const outboundLine = $derived(buildLinePath(points.map((p) => ({ x: p.x, y: p.yOut }))));
  const outboundArea = $derived(buildAreaPath(outboundLine, points.map((p) => ({ x: p.x, y: p.yOut }))));

  const xLabels = $derived.by(() => {
    const count = width < 480 ? 3 : 5;
    const labels: { x: number; text: string }[] = [];
    for (let i = 0; i < count; i++) {
      const frac = i / (count - 1);
      const ts = timeRange.start + frac * (timeRange.end - timeRange.start);
      labels.push({
        x: padLeft + frac * innerWidth,
        text: formatShortTime(ts)
      });
    }
    return labels;
  });

  const activePoint = $derived(hoveredIndex !== null ? points[hoveredIndex] ?? null : null);

  function handlePointerMove(event: PointerEvent) {
    if (points.length === 0 || !containerEl) return;
    const rect = containerEl.getBoundingClientRect();
    const x = event.clientX - rect.left;
    let bestIdx = 0;
    let bestDist = Infinity;
    for (let i = 0; i < points.length; i++) {
      const dist = Math.abs(points[i].x - x);
      if (dist < bestDist) {
        bestDist = dist;
        bestIdx = i;
      }
    }
    hoveredIndex = bestDist <= 48 ? bestIdx : null;
  }

  function handlePointerLeave() {
    hoveredIndex = null;
  }

  function formatTick(val: number): string {
    if (val >= 10) return val.toFixed(0);
    if (val === 0) return '0';
    return Number.isInteger(val) ? String(val) : val.toFixed(1);
  }
</script>

<div class="flex flex-col gap-3">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div class="flex flex-wrap items-center gap-4 text-xs text-zinc-300">
      <div class="flex items-center gap-2">
        <span class="inline-block h-0.5 w-4 rounded-full bg-sky-400" aria-hidden="true"></span>
        <span>{t('chart.inboundLabel')}</span>
      </div>
      <div class="flex items-center gap-2">
        <span
          class="inline-block h-0 w-4 border-t-2 border-dashed border-purple-400"
          aria-hidden="true"
        ></span>
        <span>{t('chart.outboundLabel')}</span>
      </div>
    </div>

    <div class="flex items-center gap-2 text-xs text-zinc-400">
      <span
        class={`inline-block h-1.5 w-1.5 rounded-full ${connected ? 'bg-emerald-400' : 'bg-amber-400'}`}
        aria-hidden="true"
      ></span>
      <span class="font-mono-num">
        {samples.length > 0
          ? t('chart.recentSamples', {
              seconds: Math.max(1, Math.round((timeRange.end - timeRange.start) / 1000))
            })
          : t('chart.waitingSamples')}
      </span>
    </div>
  </div>

  <div
    bind:this={containerEl}
    class="relative w-full select-none"
    onpointermove={handlePointerMove}
    onpointerdown={handlePointerMove}
    onpointerleave={handlePointerLeave}
    role="img"
    aria-label={t('chart.ariaLabel')}
  >
    {#if samples.length === 0}
      <div
        class="flex h-[248px] flex-col items-center justify-center rounded-xl border border-dashed border-white/10 bg-zinc-950/45 px-6 text-center"
      >
        <div
          class="mb-3 flex h-11 w-11 items-center justify-center rounded-xl border border-white/10 bg-zinc-900/80 text-zinc-400"
        >
          <Icon name="activity" size={20} />
        </div>
        <p class="text-sm font-medium text-zinc-200">{t('chart.emptyTitle')}</p>
        <p class="mt-1 max-w-sm text-xs leading-relaxed text-zinc-400">
          {connected ? t('chart.emptyConnected') : t('chart.emptyConnecting')}
        </p>
      </div>
    {:else}
      <svg {width} {height} viewBox={`0 0 ${width} ${height}`} class="block w-full overflow-visible">
        <defs>
          <linearGradient id="inbound-area-grad" x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stop-color="#38bdf8" stop-opacity="0.28" />
            <stop offset="100%" stop-color="#38bdf8" stop-opacity="0.01" />
          </linearGradient>
          <linearGradient id="outbound-area-grad" x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stop-color="#c084fc" stop-opacity="0.2" />
            <stop offset="100%" stop-color="#c084fc" stop-opacity="0.01" />
          </linearGradient>
        </defs>

        <!-- Horizontal grid lines + y labels -->
        {#each yTicks as tick (tick)}
          {const y = $derived(mapY(tick))}
          <line
            x1={padLeft}
            x2={width - padRight}
            y1={y}
            y2={y}
            stroke="rgba(255,255,255,0.07)"
            stroke-width="1"
            stroke-dasharray={tick === 0 ? undefined : '2 4'}
          />
          <text
            x={padLeft - 10}
            y={y + 4}
            text-anchor="end"
            fill="#a1a1aa"
            font-size="11"
            class="font-mono-num"
          >
            {formatTick(tick)}
          </text>
        {/each}

        <!-- Unit hint -->
        <text x={padLeft - 10} y={padTop - 8} text-anchor="end" fill="#71717a" font-size="10">
          Mbps
        </text>

        <!-- X-axis labels -->
        {#each xLabels as label, idx (`${idx}-${label.text}`)}
          <text
            x={label.x}
            y={height - 8}
            text-anchor={idx === 0 ? 'start' : idx === xLabels.length - 1 ? 'end' : 'middle'}
            fill="#a1a1aa"
            font-size="11"
            class="font-mono-num"
          >
            {label.text}
          </text>
        {/each}

        <!-- Areas -->
        {#if outboundArea}
          <path d={outboundArea} fill="url(#outbound-area-grad)" />
        {/if}
        {#if inboundArea}
          <path d={inboundArea} fill="url(#inbound-area-grad)" />
        {/if}

        <!-- Lines -->
        {#if outboundLine}
          <path
            d={outboundLine}
            fill="none"
            stroke="#c084fc"
            stroke-width="2"
            stroke-dasharray="5 3"
            stroke-linecap="round"
            stroke-linejoin="round"
          />
        {/if}
        {#if inboundLine}
          <path
            d={inboundLine}
            fill="none"
            stroke="#38bdf8"
            stroke-width="2.2"
            stroke-linecap="round"
            stroke-linejoin="round"
          />
        {/if}

        <!-- Latest points -->
        {#if points.length === 1}
          <circle cx={points[0].x} cy={points[0].yOut} r="3.5" fill="#c084fc" />
          <circle cx={points[0].x} cy={points[0].yIn} r="3.5" fill="#38bdf8" />
        {/if}

        <!-- Hover crosshair & markers -->
        {#if activePoint}
          <line
            x1={activePoint.x}
            x2={activePoint.x}
            y1={padTop}
            y2={padTop + innerHeight}
            stroke="rgba(255,255,255,0.22)"
            stroke-width="1"
          />
          <circle
            cx={activePoint.x}
            cy={activePoint.yOut}
            r="4.5"
            fill="#c084fc"
            stroke="#09090b"
            stroke-width="2"
          />
          <circle
            cx={activePoint.x}
            cy={activePoint.yIn}
            r="4.5"
            fill="#38bdf8"
            stroke="#09090b"
            stroke-width="2"
          />
        {/if}
      </svg>

      {#if activePoint}
        {const placeLeft = $derived(activePoint.x > width * 0.58)}
        {const tipWidth = $derived(width < 420 ? 156 : 176)}
        <div
          style={`top: 8px; width: ${tipWidth}px; ${
            placeLeft
              ? `left: ${Math.max(8, activePoint.x - tipWidth - 10)}px;`
              : `left: ${Math.min(Math.max(8, width - tipWidth - 8), activePoint.x + 10)}px;`
          }`}
          class="pointer-events-none absolute z-10 rounded-xl border border-white/14 bg-zinc-950/95 px-3 py-2.5 text-xs shadow-xl backdrop-blur-md"
        >
          <div class="font-mono-num mb-1.5 border-b border-white/8 pb-1 text-zinc-400">
            {formatShortTime(activePoint.sample.timestamp)}
          </div>
          <div class="flex items-center justify-between gap-3 py-0.5">
            <span class="flex items-center gap-1.5 text-zinc-300">
              <span class="h-2 w-2 rounded-full bg-sky-400" aria-hidden="true"></span>
              {t('chart.inboundShort')}
            </span>
            <span class="font-mono-num font-medium text-sky-300">
              {activePoint.sample.inboundMbps.toFixed(2)} Mbps
            </span>
          </div>
          <div class="flex items-center justify-between gap-3 py-0.5">
            <span class="flex items-center gap-1.5 text-zinc-300">
              <span class="h-2 w-2 rounded-full bg-purple-400" aria-hidden="true"></span>
              {t('chart.outboundShort')}
            </span>
            <span class="font-mono-num font-medium text-purple-300">
              {activePoint.sample.outboundMbps.toFixed(2)} Mbps
            </span>
          </div>
        </div>
      {/if}
    {/if}
  </div>
</div>
