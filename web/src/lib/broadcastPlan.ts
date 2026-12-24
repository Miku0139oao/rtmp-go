import { formatCancelPlanResult, maskSecret } from './format';
import { t, tPlural } from './i18n/index.svelte';
import { toast } from './stores/toast.svelte';
import type { BroadcastPlanSummary, Relay, StreamKey } from './types';

export const EMPTY_PLAN_SUMMARY: Readonly<BroadcastPlanSummary> = Object.freeze({
  pending_overrides: 0,
  live_overrides: 0,
  revertible_defaults: 0
});

export function getPlanSummary(k: Pick<StreamKey, 'broadcast_plan'>): BroadcastPlanSummary {
  return k.broadcast_plan ?? EMPTY_PLAN_SUMMARY;
}

export function clearedPlanSummary(): BroadcastPlanSummary {
  return {
    pending_overrides: 0,
    live_overrides: 0,
    revertible_defaults: 0
  };
}

export function hasScheduledPlan(s: BroadcastPlanSummary): boolean {
  return s.pending_overrides > 0 || s.revertible_defaults > 0;
}

export function formatSetupSummaryCounts(overrides: number, defaults: number): string {
  const parts: string[] = [];
  if (overrides > 0) {
    parts.push(tPlural(overrides, 'plan.summaryOverrides_one', 'plan.summaryOverrides_other'));
  }
  if (defaults > 0) {
    parts.push(tPlural(defaults, 'plan.summaryDefaults_one', 'plan.summaryDefaults_other'));
  }
  return parts.join(t('plan.summaryCountsSeparator'));
}

export function streamKeyLabel(k: Pick<StreamKey, 'title' | 'stream_key'>): string {
  return k.title || maskSecret(k.stream_key);
}

export function revertibleRelays(relays: readonly Relay[]): Relay[] {
  return relays.filter((r) => Boolean(r.revertible_default));
}

/**
 * Stable fingerprint of the plan-relevant per-key relay state (persistent
 * default, temporary switches and revertible default changes). Live runtime
 * state (connection state, candidate owner, ...) is excluded. Used to detect
 * that a key's broadcast setup was changed elsewhere before a long-lived toast
 * action cancels it.
 */
export function relayPlanSignature(relays: readonly Relay[]): string {
  return relays
    .map((r) =>
      [
        r.id,
        r.is_enabled ? 1 : 0,
        r.binding_enabled ? 1 : 0,
        typeof r.live_override === 'boolean' ? (r.live_override ? 1 : 0) : '-',
        typeof r.pending_override === 'boolean' ? (r.pending_override ? 1 : 0) : '-',
        r.revertible_default ? 1 : 0,
        typeof r.restore_default_to === 'boolean' ? (r.restore_default_to ? 1 : 0) : '-'
      ].join(':')
    )
    .sort()
    .join('|');
}

export function notifyCancelPlanResult(cleared: number, restored: number, key: string): void {
  const res = formatCancelPlanResult(cleared, restored, key);
  if (res.noop) {
    toast.info(res.message);
  } else {
    toast.success(res.message);
  }
}
