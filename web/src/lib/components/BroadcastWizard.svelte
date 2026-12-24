<script lang="ts">
  import { tick, untrack } from 'svelte';
  import { api, ApiError } from '../api';
  import {
    clearedPlanSummary,
    formatSetupSummaryCounts,
    getPlanSummary,
    notifyCancelPlanResult,
    relayPlanSignature,
    revertibleRelays,
    streamKeyLabel as formatKeyLabel
  } from '../broadcastPlan';
  import { computeGraceRemainingSeconds } from '../format';
  import { t, tPlural } from '../i18n/index.svelte';
  import { authStore } from '../stores/auth.svelte';
  import { planToastKey, relaysStore } from '../stores/relays.svelte';
  import { statsStore } from '../stores/stats.svelte';
  import { streamsStore } from '../stores/streams.svelte';
  import { toast } from '../stores/toast.svelte';
  import type {
    BroadcastPlanResponse,
    BroadcastPlanTarget,
    Relay,
    StreamKey
  } from '../types';
  import CancelPlanButton from './CancelPlanButton.svelte';
  import Icon from './Icon.svelte';
  import Modal from './Modal.svelte';
  import PlatformIcon from './PlatformIcon.svelte';
  import StatusBadge from './StatusBadge.svelte';
  import Toggle from './Toggle.svelte';

  type WizardStep = 1 | 2 | 3;

  type RelayDraft = {
    enabled: boolean;
    rememberDefault: boolean;
  };

  let {
    open,
    initialKeyId = null,
    onclose,
    onapplied
  }: {
    open: boolean;
    initialKeyId?: number | null;
    onclose: () => void;
    onapplied?: (result: BroadcastPlanResponse) => void | Promise<void>;
  } = $props();

  let step = $state<WizardStep>(1);

  // Step 1: stream keys
  let keys = $state<StreamKey[]>([]);
  let keysLoading = $state(false);
  let keysError = $state<string | null>(null);
  let selectedKeyId = $state<number | null>(null);

  // Step 2: per-key relays & drafts
  let relays = $state<Relay[]>([]);
  let relaysLoading = $state(false);
  let relaysError = $state<string | null>(null);
  let loadedRelaysForKeyId = $state<number | null>(null);
  let loadedLiveForKey = $state<boolean | null>(null);
  let serverKeyIsLive = $state<boolean | null>(null);
  let drafts = $state<Record<number, RelayDraft>>({});

  // Step 3: submit
  let submitting = $state(false);
  let cancellingLocal = $state(false);
  let cancellingKeyId = $state<number | null>(null);
  let submitError = $state<string | null>(null);

  // Captured on the closed -> open transition so Step 1 can jump straight to Step 2.
  let openInitialKeyId: number | null = null;

  // Focus management: moving between steps replaces the footer buttons, so
  // focus is moved to the step content/alert instead of falling back to <body>.
  async function focusSelector(selector: string) {
    await tick();
    document.querySelector<HTMLElement>(selector)?.focus();
  }
  function focusErrorAlert() {
    void focusSelector('[data-wizard-error]');
  }

  let keysSeq = 0;
  let relaysSeq = 0;

  const liveStreamByKeyId = $derived.by(() => {
    const map = new Map<number, (typeof streamsStore.items)[number]>();
    for (const s of streamsStore.items) {
      map.set(s.stream_key_id, s);
    }
    return map;
  });

  const selectedKey = $derived(
    selectedKeyId !== null ? (keys.find((k) => k.id === selectedKeyId) ?? null) : null
  );

  function isKeyLive(k: StreamKey): boolean {
    return k.is_enabled && (liveStreamByKeyId.has(k.id) || k.is_live);
  }

  function hasPlanSetup(k: StreamKey): boolean {
    const p = getPlanSummary(k);
    return p.pending_overrides > 0 || p.live_overrides > 0 || p.revertible_defaults > 0;
  }

  const selectedKeyPlanSummary = $derived(selectedKey ? getPlanSummary(selectedKey) : null);

  const selectedKeyOverridesCount = $derived.by(() => {
    const summaryCount = selectedKeyPlanSummary
      ? selectedKeyPlanSummary.pending_overrides + selectedKeyPlanSummary.live_overrides
      : 0;
    if (summaryCount > 0) return summaryCount;
    if (selectedKey && loadedRelaysForKeyId === selectedKey.id) {
      return relays.filter(
        (r) => typeof r.live_override === 'boolean' || typeof r.pending_override === 'boolean'
      ).length;
    }
    return 0;
  });

  const selectedKeyDefaultsCount = $derived(
    selectedKeyPlanSummary ? selectedKeyPlanSummary.revertible_defaults : 0
  );

  const selectedKeyHasSetup = $derived.by(() => {
    if (!selectedKey) return false;
    if (hasPlanSetup(selectedKey)) return true;
    if (loadedRelaysForKeyId === selectedKey.id) {
      return relays.some(
        (r) => typeof r.live_override === 'boolean' || typeof r.pending_override === 'boolean'
      );
    }
    return false;
  });

  const cancelPlanBusy = $derived(
    cancellingLocal || (selectedKey ? relaysStore.isCancellingPlan(selectedKey.id) : false)
  );

  const selectedKeyRevertibleRelays = $derived(
    selectedKey && loadedRelaysForKeyId === selectedKey.id ? revertibleRelays(relays) : []
  );

  function canManageRelay(relay: Relay): boolean {
    return authStore.isAdmin || relay.user_id === (authStore.user?.id ?? -1);
  }

  function getBindingEnabled(relay: Relay): boolean {
    return typeof relay.binding_enabled === 'boolean' ? relay.binding_enabled : true;
  }

  function hasExistingLiveOverride(relay: Relay): boolean {
    return typeof relay.live_override === 'boolean';
  }

  function hasExistingPendingOverride(relay: Relay): boolean {
    return typeof relay.pending_override === 'boolean';
  }

  function isOneTimeMissingSecret(relay: Relay): boolean {
    return relay.state === 'awaiting_secret' || (relay.is_one_time && relay.stream_secret === '');
  }

  function stateText(on: boolean): string {
    return on ? t('wizard.stateOn') : t('wizard.stateOff');
  }

  // Prefer server-side per-key relay override signals when available, so live vs
  // offline wording never contradicts live_override / pending_override fields.
  const selectedKeyIsLive = $derived.by(() => {
    if (!selectedKey) return false;
    // The live stream store is the freshest signal: if the key went live while
    // the wizard was open, the cached offline relays (pending_override) must
    // not keep claiming it is offline.
    if (liveStreamByKeyId.has(selectedKey.id)) return true;
    if (selectedKey.is_live) return true;
    if (loadedRelaysForKeyId === selectedKey.id) {
      if (relays.some((r) => typeof r.live_override === 'boolean')) return true;
      if (relays.some((r) => typeof r.pending_override === 'boolean')) return false;
      if (serverKeyIsLive !== null) return serverKeyIsLive;
    }
    return false;
  });

  const actionableRelays = $derived(relays.filter((r) => r.is_enabled && canManageRelay(r)));
  const unchangedRelays = $derived(relays.filter((r) => !r.is_enabled || !canManageRelay(r)));

  const draftsDirty = $derived.by(() => {
    if (!selectedKey || loadedRelaysForKeyId !== selectedKey.id || loadedLiveForKey === null) {
      return false;
    }
    const baseline = buildInitialDrafts(relays, loadedLiveForKey);
    for (const r of actionableRelays) {
      const d = drafts[r.id];
      const b = baseline[r.id];
      if (d && b && (d.enabled !== b.enabled || d.rememberDefault !== b.rememberDefault)) {
        return true;
      }
    }
    return false;
  });

  type ActionableRow = {
    relay: Relay;
    bindingOn: boolean;
    draft: RelayDraft;
    existing: boolean | undefined;
    differs: boolean;
    desired: boolean | undefined;
    defaultChanged: boolean;
    changed: boolean;
    clearedOverride: boolean;
  };

  const actionableRows = $derived.by((): ActionableRow[] => {
    const liveNow = loadedLiveForKey ?? selectedKeyIsLive;
    return actionableRelays.map((relay) => {
      const bindingOn = getBindingEnabled(relay);
      const draft = getDraft(relay);
      const existing = liveNow ? relay.live_override : relay.pending_override;
      const differs = draft.enabled !== bindingOn;
      const desired = differs ? draft.enabled : undefined;
      const defaultChanged = differs && draft.rememberDefault;
      const changed = defaultChanged || desired !== existing;
      const clearedOverride =
        changed && desired === undefined && existing !== undefined && !defaultChanged;
      return {
        relay,
        bindingOn,
        draft,
        existing,
        differs,
        desired,
        defaultChanged,
        changed,
        clearedOverride
      };
    });
  });

  const changedRows = $derived(actionableRows.filter((row) => row.changed));
  const unchangedActionableRows = $derived(actionableRows.filter((row) => !row.changed));

  const canAdvanceFromStep1 = $derived(
    selectedKey !== null && selectedKey.is_enabled && !keysLoading
  );
  const firstEnabledKeyId = $derived(keys.find((k) => k.is_enabled)?.id ?? null);

  const canAdvanceFromStep2 = $derived(
    !relaysLoading && !relaysError && selectedKey !== null && actionableRelays.length > 0
  );

  function getDraft(relay: Relay): RelayDraft {
    return (
      drafts[relay.id] ?? {
        enabled: getBindingEnabled(relay),
        rememberDefault: false
      }
    );
  }

  function buildInitialDrafts(list: Relay[], live: boolean): Record<number, RelayDraft> {
    const next: Record<number, RelayDraft> = {};
    for (const r of list) {
      const bindingOn = getBindingEnabled(r);
      let enabled = bindingOn;
      if (!r.is_enabled) {
        enabled = false;
      } else if (live && typeof r.live_override === 'boolean') {
        enabled = r.live_override;
      } else if (!live && typeof r.pending_override === 'boolean') {
        enabled = r.pending_override;
      }
      next[r.id] = { enabled, rememberDefault: false };
    }
    return next;
  }

  function resetTransient() {
    keysSeq += 1;
    relaysSeq += 1;
    step = 1;
    keys = [];
    keysLoading = false;
    keysError = null;
    selectedKeyId = null;
    relays = [];
    relaysLoading = false;
    relaysError = null;
    loadedRelaysForKeyId = null;
    loadedLiveForKey = null;
    serverKeyIsLive = null;
    drafts = {};
    submitting = false;
    cancellingLocal = false;
    cancellingKeyId = null;
    submitError = null;
  }

  async function resetAndLoadKeys(requestedKeyId: number | null) {
    resetTransient();
    openInitialKeyId = requestedKeyId;
    await loadKeys(true);
  }

  let wasOpen = false;
  $effect(() => {
    const isOpen = open;
    if (isOpen && !wasOpen) {
      wasOpen = true;
      const requestedKeyId = untrack(() => initialKeyId ?? null);
      untrack(() => {
        void resetAndLoadKeys(requestedKeyId);
      });
    } else if (!isOpen && wasOpen) {
      wasOpen = false;
      openInitialKeyId = null;
      untrack(() => {
        resetTransient();
      });
    }
  });

  async function loadKeys(autoSelect = false) {
    const seq = ++keysSeq;
    keysLoading = true;
    keysError = null;
    try {
      const res = await api.listStreamKeys();
      if (seq !== keysSeq) return;
      const list = Array.isArray(res.stream_keys) ? res.stream_keys : [];
      keys = list;

      if (openInitialKeyId !== null) {
        const requestedId = openInitialKeyId;
        openInitialKeyId = null;
        const target = list.find((k) => k.id === requestedId && k.is_enabled);
        if (target) {
          selectedKeyId = target.id;
          step = 2;
          void focusSelector('[data-wizard-step-content]');
          void loadRelaysForSelectedKey(false);
          return;
        }
      }

      if (autoSelect && selectedKeyId === null) {
        const liveEnabled = list.filter((k) => isKeyLive(k));
        if (liveEnabled.length === 1) {
          selectedKeyId = liveEnabled[0].id;
        } else {
          const enabledKeys = list.filter((k) => k.is_enabled);
          if (enabledKeys.length === 1) {
            selectedKeyId = enabledKeys[0].id;
          }
        }
      } else if (selectedKeyId !== null) {
        const stillValid = list.find((k) => k.id === selectedKeyId && k.is_enabled);
        if (!stillValid) {
          selectedKeyId = null;
          clearStep2State();
        }
      }
    } catch (err) {
      if (seq !== keysSeq) return;
      if (err instanceof ApiError && err.status === 401) return;
      keysError = err instanceof Error && err.message ? err.message : t('wizard.errLoadKeys');
    } finally {
      if (seq === keysSeq) {
        keysLoading = false;
      }
    }
  }

  function clearStep2State() {
    relaysSeq += 1;
    relays = [];
    relaysLoading = false;
    relaysError = null;
    loadedRelaysForKeyId = null;
    loadedLiveForKey = null;
    serverKeyIsLive = null;
    drafts = {};
    submitError = null;
  }

  function selectKey(key: StreamKey) {
    if (!key.is_enabled) return;
    if (selectedKeyId !== key.id) {
      selectedKeyId = key.id;
      clearStep2State();
    }
  }

  async function loadRelaysForSelectedKey(force = false) {
    if (!selectedKey) return;
    const keyId = selectedKey.id;
    if (!force && loadedRelaysForKeyId === keyId && !relaysError) {
      return;
    }

    const seq = ++relaysSeq;
    relaysLoading = true;
    relaysError = null;
    submitError = null;

    try {
      const [relaysRes, keysRes] = await Promise.all([
        api.listRelays(keyId),
        api.listStreamKeys().catch(() => null)
      ]);
      if (seq !== relaysSeq) return;

      const relayList = Array.isArray(relaysRes.relays) ? relaysRes.relays : [];
      let live = liveStreamByKeyId.has(keyId) || selectedKey.is_live;
      if (keysRes && Array.isArray(keysRes.stream_keys)) {
        keys = keysRes.stream_keys;
        const freshKey = keysRes.stream_keys.find((k) => k.id === keyId);
        if (freshKey) {
          live = freshKey.is_enabled && (liveStreamByKeyId.has(keyId) || freshKey.is_live);
        }
      }
      if (relayList.some((r) => typeof r.live_override === 'boolean')) {
        live = true;
      } else if (relayList.some((r) => typeof r.pending_override === 'boolean')) {
        live = false;
      }

      serverKeyIsLive = live;
      relays = relayList;
      loadedRelaysForKeyId = keyId;
      loadedLiveForKey = live;
      drafts = buildInitialDrafts(relayList, live);
    } catch (err) {
      if (seq !== relaysSeq) return;
      if (err instanceof ApiError && err.status === 401) return;
      relaysError = err instanceof Error && err.message ? err.message : t('wizard.errLoadRelays');
    } finally {
      if (seq === relaysSeq) {
        relaysLoading = false;
      }
    }
  }

  function setTargetEnabled(relay: Relay, nextEnabled: boolean) {
    const bindingOn = getBindingEnabled(relay);
    const current = getDraft(relay);
    drafts = {
      ...drafts,
      [relay.id]: {
        enabled: nextEnabled,
        rememberDefault: nextEnabled !== bindingOn ? current.rememberDefault : false
      }
    };
  }

  function setTargetRememberDefault(relay: Relay, remember: boolean) {
    const bindingOn = getBindingEnabled(relay);
    const current = getDraft(relay);
    drafts = {
      ...drafts,
      [relay.id]: {
        enabled: current.enabled,
        rememberDefault: current.enabled !== bindingOn ? remember : false
      }
    };
  }

  function goToStep(target: WizardStep) {
    if (submitting || cancelPlanBusy) return;
    if (target === 1) {
      submitError = null;
      step = 1;
      void focusSelector('[data-wizard-step-content]');
      return;
    }
    if (target === 2) {
      if (!canAdvanceFromStep1) return;
      submitError = null;
      step = 2;
      void loadRelaysForSelectedKey(false);
      void focusSelector('[data-wizard-step-content]');
      return;
    }
    if (target === 3) {
      if (!canAdvanceFromStep1 || !canAdvanceFromStep2) return;
      submitError = null;
      step = 3;
      void focusSelector('[data-wizard-step-content]');
    }
  }

  function onKeyNav(e: KeyboardEvent, current: StreamKey) {
    const enabled = keys.filter((k) => k.is_enabled);
    if (enabled.length === 0) return;
    const idx = enabled.findIndex((k) => k.id === current.id);
    if (idx < 0) return;
    let nextIdx = idx;
    switch (e.key) {
      case 'ArrowDown':
      case 'ArrowRight':
        nextIdx = (idx + 1) % enabled.length;
        break;
      case 'ArrowUp':
      case 'ArrowLeft':
        nextIdx = (idx - 1 + enabled.length) % enabled.length;
        break;
      case 'Home':
        nextIdx = 0;
        break;
      case 'End':
        nextIdx = enabled.length - 1;
        break;
      default:
        return;
    }
    e.preventDefault();
    const next = enabled[nextIdx];
    selectKey(next);
    void tick().then(() => document.getElementById(`wizard-key-${next.id}`)?.focus());
  }

  function handleClose() {
    if (submitting || cancelPlanBusy) return;
    onclose();
  }

  async function handleCancelDisabledPlan(key: StreamKey) {
    if (cancellingLocal || relaysStore.isCancellingPlan(key.id)) return;
    const trigger = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    cancellingLocal = true;
    cancellingKeyId = key.id;
    try {
      const res = await relaysStore.cancelBroadcastPlan(key.id);
      notifyCancelPlanResult(res.overrides_cleared, res.defaults_restored, formatKeyLabel(key));
      keys = keys.map((k) =>
        k.id === key.id ? { ...k, broadcast_plan: res.broadcast_plan ?? clearedPlanSummary() } : k
      );
      await tick();
      const active = document.activeElement;
      if (active === trigger || active === null || active === document.body) {
        document.querySelector<HTMLElement>('[data-wizard-step-content]')?.focus();
      }
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t('plan.cancelFailed'));
    } finally {
      cancellingLocal = false;
      cancellingKeyId = null;
    }
  }

  async function handleCancelPlanInWizard() {
    if (!selectedKey || submitting || relaysStore.isCancellingPlan(selectedKey.id) || cancellingLocal) {
      return;
    }
    const keyId = selectedKey.id;
    const keyLabel = formatKeyLabel(selectedKey);
    const trigger = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const seq = ++relaysSeq;
    const loadedLive = loadedLiveForKey;
    const initialBefore =
      loadedRelaysForKeyId === keyId && loadedLive !== null
        ? buildInitialDrafts(relays, loadedLive)
        : null;

    cancellingLocal = true;
    cancellingKeyId = keyId;
    submitError = null;
    try {
      const res = await relaysStore.cancelBroadcastPlan(keyId);
      notifyCancelPlanResult(res.overrides_cleared, res.defaults_restored, keyLabel);

      if (seq === relaysSeq && open && selectedKeyId === keyId) {
        keys = keys.map((k) =>
          k.id === keyId ? { ...k, broadcast_plan: res.broadcast_plan ?? clearedPlanSummary() } : k
        );

        const relayList = Array.isArray(res.relays) ? res.relays : [];
        const live = res.live || liveStreamByKeyId.has(keyId);
        const freshInitial = buildInitialDrafts(relayList, live);
        const nextDrafts: Record<number, RelayDraft> = { ...freshInitial };
        if (initialBefore) {
          // Compare against the drafts as they are now (not a pre-request
          // snapshot) so edits made while the request was in flight are kept.
          const currentDrafts: Record<number, RelayDraft> = { ...drafts };
          for (const r of relayList) {
            if (!r.is_enabled || !canManageRelay(r)) continue;
            const p = currentDrafts[r.id];
            const b = initialBefore[r.id];
            if (p && b && (p.enabled !== b.enabled || p.rememberDefault !== b.rememberDefault)) {
              nextDrafts[r.id] = {
                enabled: p.enabled,
                rememberDefault: p.enabled !== getBindingEnabled(r) ? p.rememberDefault : false
              };
            }
          }
        }

        serverKeyIsLive = live;
        relays = relayList;
        relaysError = null;
        relaysLoading = false;
        loadedRelaysForKeyId = keyId;
        loadedLiveForKey = live;
        drafts = nextDrafts;
      }

      // Cancelling removes the existing-setup strip (and the focused button
      // inside it), so move focus back to the step content unless the user has
      // already moved focus to another control in the meantime.
      await tick();
      const active = document.activeElement;
      if (active === trigger || active === null || active === document.body) {
        document.querySelector<HTMLElement>('[data-wizard-step-content]')?.focus();
      }
    } catch (err) {
      submitError = err instanceof Error && err.message ? err.message : t('plan.cancelFailed');
      focusErrorAlert();
    } finally {
      cancellingLocal = false;
      cancellingKeyId = null;
    }
  }

  async function handleApply() {
    if (
      !selectedKey ||
      submitting ||
      cancelPlanBusy ||
      actionableRelays.length === 0 ||
      changedRows.length === 0
    ) {
      return;
    }
    const appliedChangeCount = changedRows.length;

    // The modal may stay open for a while: re-check liveness and the persistent
    // defaults before submitting so a broadcast starting/ending or a default
    // changed elsewhere cannot turn the reviewed summary into a different
    // server-side decision.
    submitting = true;
    submitError = null;
    try {
      const [freshRelaysRes, freshKeysRes] = await Promise.all([
        api.listRelays(selectedKey.id),
        api.listStreamKeys().catch(() => null)
      ]);
      const freshList = Array.isArray(freshRelaysRes.relays) ? freshRelaysRes.relays : [];
      const freshKeys =
        freshKeysRes && Array.isArray(freshKeysRes.stream_keys) ? freshKeysRes.stream_keys : null;
      const freshKey = freshKeys?.find((k) => k.id === selectedKey.id) ?? selectedKey;
      let freshLive = liveStreamByKeyId.has(selectedKey.id) || freshKey.is_live;
      if (freshList.some((r) => typeof r.live_override === 'boolean')) freshLive = true;
      else if (freshList.some((r) => typeof r.pending_override === 'boolean')) freshLive = false;
      // Compare against the liveness the drafts were built with, not the
      // reactive badge (which may already reflect the new stream state).
      const cachedLive = loadedLiveForKey ?? selectedKeyIsLive;
      const cachedById = new Map(relays.map((r) => [r.id, r]));
      const actionableFresh = freshList.filter((r) => r.is_enabled && canManageRelay(r));
      let stale =
        loadedRelaysForKeyId !== selectedKey.id ||
        freshLive !== cachedLive ||
        actionableFresh.length !== actionableRelays.length;
      if (!stale) {
        for (const r of actionableFresh) {
          const c = cachedById.get(r.id);
          const cachedOverride = cachedLive ? c?.live_override : c?.pending_override;
          const freshOverride = freshLive ? r.live_override : r.pending_override;
          if (!c || c.binding_enabled !== r.binding_enabled || cachedOverride !== freshOverride) {
            stale = true;
            break;
          }
        }
      }
      if (stale) {
        if (freshKeys) keys = freshKeys;
        serverKeyIsLive = freshLive;
        loadedRelaysForKeyId = selectedKey.id;
        loadedLiveForKey = freshLive;
        relays = freshList;
        drafts = buildInitialDrafts(freshList, freshLive);
        submitError = t('wizard.staleReloaded');
        submitting = false;
        focusErrorAlert();
        return;
      }
    } catch (err) {
      submitError = err instanceof Error && err.message ? err.message : t('wizard.applyFailed');
      submitting = false;
      focusErrorAlert();
      return;
    }

    const targets: BroadcastPlanTarget[] = actionableRelays.map((r) => {
      const draft = getDraft(r);
      const bindingOn = getBindingEnabled(r);
      return {
        relay_id: r.id,
        enabled: draft.enabled,
        remember_default: draft.enabled !== bindingOn ? draft.rememberDefault : false
      };
    });

    try {
      const capturedKeyId = selectedKey.id;
      const capturedKeyLabel = formatKeyLabel(selectedKey);
      const res = await relaysStore.setBroadcastPlan(capturedKeyId, targets);
      const appliedRevision = relaysStore.planRevision[capturedKeyId] ?? 0;
      const message = res.live
        ? tPlural(appliedChangeCount, 'wizard.toastAppliedLive_one', 'wizard.toastAppliedLive_other', {
            key: capturedKeyLabel
          })
        : tPlural(
            appliedChangeCount,
            'wizard.toastAppliedOffline_one',
            'wizard.toastAppliedOffline_other',
            { key: capturedKeyLabel }
          );
      const bp = res.broadcast_plan;
      const hasSetupAfter = bp
        ? bp.pending_overrides + bp.live_overrides + bp.revertible_defaults > 0
        : true;
      const toastKey = planToastKey(capturedKeyId);
      const expectedSignature = relayPlanSignature(Array.isArray(res.relays) ? res.relays : []);

      if (hasSetupAfter) {
        toast.success(
          message,
          0,
          {
            // The toast outlives the wizard and the page that opened it, so the
            // action cancels the key's broadcast setup through the API (the same
            // as the cancel buttons) and lets the store-wide planVersion signal
            // refresh whichever page is mounted when it finishes.
            label: t('plan.toastCancelAction'),
            tone: 'warning',
            ariaLabel: t('plan.cancelForKeyAria', { key: capturedKeyLabel }),
            run: async () => {
              if ((relaysStore.planRevision[capturedKeyId] ?? 0) !== appliedRevision) {
                toast.info(t('plan.toastStaleAction', { key: capturedKeyLabel }));
                return;
              }
              // Re-read the key's current setup so changes made in another tab
              // or through other switches also invalidate this old toast action.
              let latestRelays: Relay[];
              try {
                const latest = await api.listRelays(capturedKeyId);
                latestRelays = Array.isArray(latest.relays) ? latest.relays : [];
              } catch (err) {
                toast.error(err instanceof Error && err.message ? err.message : t('plan.cancelFailed'));
                // Rethrow so the toast keeps its button and can be retried.
                throw err;
              }
              if (relayPlanSignature(latestRelays) !== expectedSignature) {
                toast.info(t('plan.toastStaleAction', { key: capturedKeyLabel }));
                return;
              }
              let cancelRes;
              try {
                cancelRes = await relaysStore.cancelBroadcastPlan(capturedKeyId);
              } catch (err) {
                toast.error(err instanceof Error && err.message ? err.message : t('plan.cancelFailed'));
                // Rethrow so the toast keeps its button and can be retried.
                throw err;
              }
              notifyCancelPlanResult(
                cancelRes.overrides_cleared,
                cancelRes.defaults_restored,
                capturedKeyLabel
              );
            }
          },
          toastKey
        );
      } else {
        toast.success(message, 3000, undefined, toastKey);
      }
      onclose();
      void onapplied?.(res);
    } catch (err) {
      submitError = err instanceof Error && err.message ? err.message : t('wizard.applyFailed');
      focusErrorAlert();
    } finally {
      submitting = false;
    }
  }

  function formatReconnecting(graceUntil: string | undefined): string {
    const remaining = computeGraceRemainingSeconds(graceUntil, statsStore.serverNowMs);
    return remaining !== null
      ? t('streams.stateReconnectingCountdown', { seconds: remaining })
      : t('streams.stateReconnecting');
  }

  const stepMeta = $derived([
    { num: 1 as WizardStep, title: t('wizard.step1Title') },
    { num: 2 as WizardStep, title: t('wizard.step2Title') },
    { num: 3 as WizardStep, title: t('wizard.step3Title') }
  ]);
</script>

<Modal
  {open}
  title={t('wizard.title')}
  description={t('wizard.desc')}
  size="lg"
  dismissible={!submitting && !cancelPlanBusy}
  onclose={handleClose}
>
  <div
    class="space-y-5 focus:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-emerald-400/60"
    tabindex="-1"
    data-wizard-step-content
  >
    <!-- Step Indicator -->
    <nav aria-label={t('wizard.stepsAria')} class="space-y-2">
      <div class="flex items-center justify-between text-[11px] font-medium text-zinc-400 sm:hidden">
        <span>{t('wizard.stepProgress', { current: step, total: 3 })}</span>
        <span class="text-zinc-200">{stepMeta[step - 1].title}</span>
      </div>

      <ol class="grid grid-cols-3 gap-2">
        {#each stepMeta as item (item.num)}
          {const active = $derived(step === item.num)}
          {const completed = $derived(step > item.num)}
          <li aria-current={active ? 'step' : undefined} class="min-w-0">
            <button
              type="button"
              disabled={!completed || submitting || cancelPlanBusy}
              onclick={() => {
                if (completed) goToStep(item.num);
              }}
              class={`flex w-full items-center gap-2 rounded-xl border px-2.5 py-2 text-left transition-colors sm:px-3 ${
                active
                  ? 'border-emerald-500/45 bg-emerald-500/12 text-zinc-50'
                  : completed
                    ? 'cursor-pointer border-emerald-500/25 bg-zinc-900/80 text-zinc-200 hover:border-emerald-400/45 hover:bg-zinc-800/80 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70'
                    : 'cursor-default border-white/8 bg-zinc-950/60 text-zinc-500'
              }`}
            >
              <span
                aria-hidden="true"
                class={`inline-flex h-5.5 w-5.5 shrink-0 items-center justify-center rounded-full text-[11px] font-semibold ${
                  active
                    ? 'bg-emerald-500 text-zinc-950'
                    : completed
                      ? 'bg-emerald-500/20 text-emerald-300'
                      : 'bg-zinc-800 text-zinc-400'
                }`}
              >
                {#if completed}
                  <Icon name="check" size={12} strokeWidth={2.5} />
                {:else}
                  {item.num}
                {/if}
              </span>
              <span class="min-w-0 truncate text-xs font-medium">{item.title}</span>
            </button>
          </li>
        {/each}
      </ol>
    </nav>

    <!-- STEP 1: Choose Stream Key -->
    {#if step === 1}
      <div class="space-y-3">
        <p class="text-sm font-medium text-zinc-200">{t('wizard.step1Hint')}</p>

        {#if keysError}
          <div
            role="alert"
            class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-rose-500/30 bg-rose-500/10 px-4 py-3 text-xs text-rose-200"
          >
            <div class="flex min-w-0 items-center gap-2">
              <Icon name="alert" size={15} class="shrink-0 text-rose-400" />
              <span class="break-words">{keysError}</span>
            </div>
            <button
              type="button"
              onclick={() => loadKeys(true)}
              class="inline-flex min-h-[32px] cursor-pointer items-center gap-1 rounded-lg border border-rose-400/30 bg-rose-500/15 px-2.5 text-xs font-medium text-rose-100 hover:bg-rose-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400"
            >
              <Icon name="refresh" size={13} />
              <span>{t('common.retry')}</span>
            </button>
          </div>
        {:else if keysLoading}
          <div class="flex items-center justify-center gap-2 rounded-xl border border-white/8 bg-zinc-950/45 px-4 py-10 text-xs text-zinc-400">
            <Icon name="spinner" size={16} />
            <span>{t('wizard.loadingKeys')}</span>
          </div>
        {:else if keys.length === 0}
          <div class="flex flex-col items-center justify-center rounded-xl border border-dashed border-white/12 bg-zinc-950/45 px-6 py-10 text-center">
            <div class="mb-3 flex h-11 w-11 items-center justify-center rounded-2xl border border-white/10 bg-zinc-900 text-zinc-400">
              <Icon name="keys" size={20} />
            </div>
            <p class="text-sm font-medium text-zinc-100">{t('wizard.noKeysTitle')}</p>
            <p class="mt-1.5 max-w-sm text-xs leading-relaxed text-zinc-400">
              {t('wizard.noKeysDesc')}
            </p>
          </div>
        {:else}
          <div
            role="radiogroup"
            aria-label={t('wizard.step1GroupAria')}
            class="space-y-2"
          >
            {#each keys as k (k.id)}
              {const live = $derived(isKeyLive(k))}
              {const liveStream = $derived(live ? liveStreamByKeyId.get(k.id) : undefined)}
              {const reconnecting = $derived(liveStream?.state === 'reconnecting')}
              {const selected = $derived(selectedKeyId === k.id && k.is_enabled)}
              {const label = $derived(formatKeyLabel(k))}
              {const planSummary = $derived(getPlanSummary(k))}
              {const hasPlan = $derived(hasPlanSetup(k))}
              {const isDisabledWithPlan = $derived(!k.is_enabled && hasPlan)}
              {#if isDisabledWithPlan}
                <div class="flex flex-col gap-2.5 rounded-xl border border-white/6 bg-zinc-950/40 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
                  <button
                    type="button"
                    role="radio"
                    id={`wizard-key-${k.id}`}
                    aria-checked={false}
                    aria-disabled="true"
                    disabled
                    tabindex={-1}
                    class="flex min-w-0 flex-1 cursor-not-allowed items-center gap-3 text-left opacity-65 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
                  >
                    <span
                      aria-hidden="true"
                      class="flex h-5 w-5 shrink-0 items-center justify-center rounded-full border border-white/20 bg-zinc-950/70"
                    ></span>

                    <div class="min-w-0 flex-1">
                      <div class="flex flex-wrap items-center gap-2">
                        <span class="truncate text-sm font-semibold text-zinc-100">{label}</span>
                        <span class="inline-flex shrink-0 items-center rounded-full border border-white/10 bg-zinc-800/80 px-2 py-0.5 text-[10px] font-medium whitespace-nowrap text-zinc-400">
                          {t('common.disabled')}
                        </span>
                        <span
                          title={t('plan.hasExistingTooltip', {
                            pending: planSummary.pending_overrides,
                            live: planSummary.live_overrides,
                            defaults: planSummary.revertible_defaults
                          })}
                          class="inline-flex shrink-0 items-center rounded-full border border-amber-500/35 bg-amber-500/12 px-2 py-0.5 text-[10px] font-medium whitespace-nowrap text-amber-300"
                        >
                          {t('plan.hasExistingBadge')}
                        </span>
                      </div>

                      <div class="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-zinc-400">
                        <span class="font-mono-num text-zinc-300">app: {k.app_name}</span>
                        {#if authStore.isAdmin}
                          <span class="text-zinc-600">·</span>
                          <span>{k.username}</span>
                        {/if}
                        <span class="text-zinc-600">·</span>
                        <span class="text-zinc-500">{t('wizard.keyDisabledHint')}</span>
                        <span class="text-zinc-600">·</span>
                        <span class="text-[11px] font-medium text-amber-300/90">
                          {formatSetupSummaryCounts(
                            planSummary.pending_overrides + planSummary.live_overrides,
                            planSummary.revertible_defaults
                          )}
                        </span>
                      </div>
                    </div>
                  </button>
                  <CancelPlanButton
                    busy={cancellingKeyId === k.id || relaysStore.isCancellingPlan(k.id)}
                    disabled={cancellingLocal || relaysStore.isCancellingPlan(k.id)}
                    ariaLabel={t('plan.cancelForKeyAria', { key: label })}
                    onclick={() => handleCancelDisabledPlan(k)}
                  />
                </div>
              {:else}
              <button
                type="button"
                role="radio"
                id={`wizard-key-${k.id}`}
                aria-checked={selected}
                aria-disabled={!k.is_enabled}
                disabled={!k.is_enabled}
                tabindex={selected || (selectedKeyId === null && k.id === firstEnabledKeyId) ? 0 : -1}
                onclick={() => selectKey(k)}
                onkeydown={(e) => onKeyNav(e, k)}
                class={`flex w-full items-center gap-3 rounded-xl border px-4 py-3 text-left transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 ${
                  !k.is_enabled
                    ? 'cursor-not-allowed border-white/6 bg-zinc-950/40 opacity-60'
                    : selected
                      ? 'cursor-pointer border-emerald-400/60 bg-emerald-500/10 ring-1 ring-emerald-400/20'
                      : 'cursor-pointer border-white/10 bg-zinc-900/70 hover:border-white/22 hover:bg-zinc-900'
                }`}
              >
                <span
                  aria-hidden="true"
                  class={`flex h-5 w-5 shrink-0 items-center justify-center rounded-full border ${
                    selected
                      ? 'border-emerald-400 bg-emerald-500/20'
                      : 'border-white/20 bg-zinc-950/70'
                  }`}
                >
                  {#if selected}
                    <span class="h-2.5 w-2.5 rounded-full bg-emerald-400"></span>
                  {/if}
                </span>

                <div class="min-w-0 flex-1">
                  <div class="flex flex-wrap items-center gap-2">
                    <span class="truncate text-sm font-semibold text-zinc-100">{label}</span>

                    {#if !k.is_enabled}
                      <span class="inline-flex shrink-0 items-center rounded-full border border-white/10 bg-zinc-800/80 px-2 py-0.5 text-[10px] font-medium whitespace-nowrap text-zinc-400">
                        {t('common.disabled')}
                      </span>
                    {:else if live}
                      {#if reconnecting}
                        <span class="tabular-nums inline-flex shrink-0 items-center gap-1 rounded-full border border-amber-500/35 bg-amber-500/12 px-2 py-0.5 text-[10px] font-semibold whitespace-nowrap text-amber-300">
                          <span class="h-1.5 w-1.5 rounded-full bg-amber-400" aria-hidden="true"></span>
                          <span>{formatReconnecting(liveStream?.grace_until)}</span>
                        </span>
                      {:else}
                        <span class="inline-flex shrink-0 items-center gap-1 rounded-full border border-emerald-500/35 bg-emerald-500/12 px-2 py-0.5 text-[10px] font-semibold whitespace-nowrap text-emerald-300">
                          <span class="h-1.5 w-1.5 rounded-full bg-emerald-400" aria-hidden="true"></span>
                          <span>{t('common.live')}</span>
                        </span>
                      {/if}
                    {:else}
                      <span class="inline-flex shrink-0 items-center gap-1 rounded-full border border-white/10 bg-zinc-800/70 px-2 py-0.5 text-[10px] font-medium whitespace-nowrap text-zinc-300">
                        <span class="h-1.5 w-1.5 rounded-full bg-zinc-500" aria-hidden="true"></span>
                        <span>{t('wizard.statusOffline')}</span>
                      </span>
                    {/if}

                    {#if hasPlan}
                      <span
                        title={t('plan.hasExistingTooltip', {
                          pending: planSummary.pending_overrides,
                          live: planSummary.live_overrides,
                          defaults: planSummary.revertible_defaults
                        })}
                        class="inline-flex shrink-0 items-center rounded-full border border-amber-500/35 bg-amber-500/12 px-2 py-0.5 text-[10px] font-medium whitespace-nowrap text-amber-300"
                      >
                        {t('plan.hasExistingBadge')}
                      </span>
                    {/if}
                  </div>

                  <div class="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-zinc-400">
                    <span class="font-mono-num text-zinc-300">app: {k.app_name}</span>
                    {#if authStore.isAdmin}
                      <span class="text-zinc-600">·</span>
                      <span>{k.username}</span>
                    {/if}
                    <span class="text-zinc-600">·</span>
                    {#if !k.is_enabled}
                      <span class="text-zinc-500">{t('wizard.keyDisabledHint')}</span>
                    {:else if k.relay_count > 0}
                      <span>
                        {tPlural(k.relay_count, 'wizard.keyRelayCount_one', 'wizard.keyRelayCount_other')}
                      </span>
                    {:else}
                      <span class="text-zinc-500">{t('wizard.keyNoRelaysHint')}</span>
                    {/if}
                    {#if hasPlan}
                      <span class="text-zinc-600">·</span>
                      <span class="text-[11px] font-medium text-amber-300/90">
                        {formatSetupSummaryCounts(
                          planSummary.pending_overrides + planSummary.live_overrides,
                          planSummary.revertible_defaults
                        )}
                      </span>
                    {/if}
                  </div>
                </div>
              </button>
              {/if}
            {/each}
          </div>
        {/if}
      </div>

    <!-- STEP 2: Choose Targets -->
    {:else if step === 2 && selectedKey}
      <div class="space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-white/8 bg-zinc-900/65 px-3.5 py-2.5">
          <div class="flex min-w-0 flex-wrap items-center gap-2">
            <span class="truncate text-sm font-semibold text-zinc-100">
              {formatKeyLabel(selectedKey)}
            </span>
            <span class="font-mono-num text-xs text-zinc-400">app: {selectedKey.app_name}</span>
          </div>
          {#if selectedKeyIsLive}
            <span class="inline-flex shrink-0 items-center gap-1.5 rounded-full border border-emerald-500/35 bg-emerald-500/12 px-2.5 py-0.5 text-[11px] font-medium whitespace-nowrap text-emerald-300">
              <span class="h-1.5 w-1.5 rounded-full bg-emerald-400" aria-hidden="true"></span>
              <span>{t('wizard.step2LiveHint')}</span>
            </span>
          {:else}
            <span class="inline-flex shrink-0 items-center gap-1.5 rounded-full border border-amber-500/30 bg-amber-500/10 px-2.5 py-0.5 text-[11px] font-medium whitespace-nowrap text-amber-200">
              <span class="h-1.5 w-1.5 rounded-full bg-amber-400" aria-hidden="true"></span>
              <span>{t('wizard.step2OfflineHint')}</span>
            </span>
          {/if}
        </div>

        {#if selectedKeyHasSetup}
          <div class="flex flex-col gap-3 rounded-xl border border-amber-500/30 bg-amber-500/8 px-3.5 py-3 sm:flex-row sm:items-center sm:justify-between">
            <div class="min-w-0 flex-1 space-y-1.5">
              <p class="text-xs leading-relaxed text-amber-100/95">
                {selectedKeyIsLive ? t('plan.existingStripLive') : t('plan.existingStrip')}
              </p>
              {#if selectedKeyOverridesCount > 0 || selectedKeyDefaultsCount > 0}
                <p class="text-[11px] font-medium text-amber-300/90">
                  {formatSetupSummaryCounts(selectedKeyOverridesCount, selectedKeyDefaultsCount)}
                </p>
              {/if}
              {#if selectedKeyRevertibleRelays.length > 0}
                <div class="flex flex-wrap gap-1.5 pt-0.5">
                  {#each selectedKeyRevertibleRelays as relay (relay.id)}
                    <span class="inline-flex max-w-full items-center gap-1.5 rounded-lg border border-amber-500/25 bg-amber-500/6 px-2 py-0.5 text-[11px] text-amber-200/90">
                      <PlatformIcon platform={relay.platform} size={12} colored />
                      <span class="truncate">{relay.name}</span>
                      <span class="text-amber-300/60" aria-hidden="true">·</span>
                      <span class="shrink-0 font-medium whitespace-nowrap text-amber-200">
                        {t('plan.restoreDefaultBadge', {
                          state: relay.restore_default_to ? t('wizard.stateOn') : t('wizard.stateOff')
                        })}
                      </span>
                    </span>
                  {/each}
                </div>
              {/if}
              {#if draftsDirty}
                <p class="text-[11px] text-amber-200/80">
                  {t('plan.cancelKeepsEdits')}
                </p>
              {/if}
            </div>
            <CancelPlanButton
              busy={cancelPlanBusy}
              disabled={submitting || relaysLoading}
              ariaLabel={t('plan.cancelForKeyAria', { key: formatKeyLabel(selectedKey) })}
              onclick={handleCancelPlanInWizard}
            />
          </div>
        {/if}

        {#if submitError}
          <div
            role="alert"
            tabindex="-1"
            data-wizard-error
            class="flex items-start gap-2 rounded-xl border border-rose-500/30 bg-rose-500/10 px-4 py-3 text-xs leading-relaxed text-rose-200 focus:outline-none"
          >
            <Icon name="alert" size={15} class="mt-0.5 shrink-0 text-rose-400" />
            <span class="break-words">{submitError}</span>
          </div>
        {/if}

        <p class="text-sm font-medium text-zinc-200">{t('wizard.step2Heading')}</p>

        {#if relaysError}
          <div
            role="alert"
            class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-rose-500/30 bg-rose-500/10 px-4 py-3 text-xs text-rose-200"
          >
            <div class="flex min-w-0 items-center gap-2">
              <Icon name="alert" size={15} class="shrink-0 text-rose-400" />
              <span class="break-words">{relaysError}</span>
            </div>
            <button
              type="button"
              onclick={() => loadRelaysForSelectedKey(true)}
              class="inline-flex min-h-[32px] cursor-pointer items-center gap-1 rounded-lg border border-rose-400/30 bg-rose-500/15 px-2.5 text-xs font-medium text-rose-100 hover:bg-rose-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400"
            >
              <Icon name="refresh" size={13} />
              <span>{t('common.retry')}</span>
            </button>
          </div>
        {:else if relaysLoading}
          <div class="flex items-center justify-center gap-2 rounded-xl border border-white/8 bg-zinc-950/45 px-4 py-10 text-xs text-zinc-400">
            <Icon name="spinner" size={16} />
            <span>{t('wizard.loadingRelays')}</span>
          </div>
        {:else if relays.length === 0}
          <div class="flex flex-col items-center justify-center rounded-xl border border-dashed border-white/12 bg-zinc-950/45 px-6 py-10 text-center">
            <div class="mb-3 flex h-11 w-11 items-center justify-center rounded-2xl border border-white/10 bg-zinc-900 text-zinc-400">
              <Icon name="share" size={20} />
            </div>
            <p class="text-sm font-medium text-zinc-100">{t('wizard.noRelaysBoundTitle')}</p>
            <p class="mt-1.5 max-w-sm text-xs leading-relaxed text-zinc-400">
              {t('wizard.noRelaysBoundDesc')}
            </p>
          </div>
        {:else}
          {#if actionableRelays.length === 0}
            <div
              role="status"
              class="flex items-start gap-2 rounded-xl border border-amber-500/30 bg-amber-500/10 px-3.5 py-2.5 text-xs leading-relaxed text-amber-200"
            >
              <Icon name="info" size={15} class="mt-0.5 shrink-0 text-amber-400" />
              <span>{t('wizard.noActionableNotice')}</span>
            </div>
          {/if}

          <div class="space-y-3">
            {#each relays as relay (relay.id)}
              {const canManage = $derived(canManageRelay(relay))}
              {const globallyDisabled = $derived(!relay.is_enabled)}
              {const bindingOn = $derived(getBindingEnabled(relay))}
              {const hasLiveOvr = $derived(hasExistingLiveOverride(relay))}
              {const hasPendingOvr = $derived(hasExistingPendingOverride(relay))}
              {const draft = $derived(getDraft(relay))}
              {const differsFromDefault = $derived(draft.enabled !== bindingOn)}
              {const missingSecret = $derived(isOneTimeMissingSecret(relay))}
              {const switchId = $derived(`wizard-relay-switch-${relay.id}`)}
              {const rememberId = $derived(`wizard-relay-remember-${relay.id}`)}

              {#if globallyDisabled}
                <div class="rounded-xl border border-dashed border-white/10 bg-zinc-950/50 p-4 opacity-75">
                  <div class="flex flex-wrap items-center justify-between gap-2">
                    <div class="flex min-w-0 items-center gap-2.5">
                      <span class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-white/8 bg-zinc-900">
                        <PlatformIcon platform={relay.platform} size={18} colored class="opacity-50" />
                      </span>
                      <div class="min-w-0">
                        <div class="truncate text-sm font-semibold text-zinc-300">{relay.name}</div>
                        <div class="text-xs text-zinc-400">{t('wizard.globalDisabledTitle')}</div>
                      </div>
                    </div>
                    <span class="inline-flex shrink-0 items-center rounded-full border border-white/10 bg-zinc-800/80 px-2.5 py-0.5 text-[11px] font-medium whitespace-nowrap text-zinc-400">
                      {t('common.disabled')}
                    </span>
                  </div>
                  <p class="mt-2 text-xs text-zinc-500">
                    {t('wizard.globalDisabledDesc')}
                  </p>
                </div>
              {:else if !canManage}
                <div class="rounded-xl border border-white/8 bg-zinc-950/50 p-4 opacity-80">
                  <div class="flex flex-wrap items-center justify-between gap-2">
                    <div class="flex min-w-0 items-center gap-2.5">
                      <span class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-white/8 bg-zinc-900">
                        <PlatformIcon platform={relay.platform} size={18} colored class="opacity-70" />
                      </span>
                      <div class="min-w-0">
                        <div class="truncate text-sm font-semibold text-zinc-200">{relay.name}</div>
                        <div class="mt-0.5 flex items-center gap-1.5 text-xs text-zinc-400">
                          <Icon name="lock" size={12} class="shrink-0" />
                          <span>{t('wizard.managedByOther')}</span>
                        </div>
                      </div>
                    </div>
                    <StatusBadge state={relay.state} showPulse={false} />
                  </div>
                </div>
              {:else}
                <div
                  class={`rounded-xl border p-4 transition-colors ${
                    differsFromDefault && !draft.rememberDefault
                      ? 'border-amber-500/35 bg-amber-500/6'
                      : draft.enabled
                        ? 'border-emerald-500/30 bg-emerald-500/5'
                        : 'border-white/10 bg-zinc-900/55'
                  }`}
                >
                  <!-- Target identity row -->
                  <div class="flex flex-wrap items-center justify-between gap-2">
                    <div class="flex min-w-0 items-center gap-2.5">
                      <span class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-white/10 bg-zinc-950/80">
                        <PlatformIcon platform={relay.platform} size={18} colored />
                      </span>
                      <div class="flex min-w-0 flex-wrap items-center gap-1.5">
                        <span class="truncate text-sm font-semibold text-zinc-100">{relay.name}</span>
                        {#if relay.is_one_time}
                          <span class="inline-flex shrink-0 items-center rounded-md border border-sky-500/30 bg-sky-500/10 px-1.5 py-0.5 text-[10px] font-medium whitespace-nowrap text-sky-300">
                            {t('streams.oneTimeBadge')}
                          </span>
                        {/if}
                      </div>
                    </div>

                    {#if selectedKeyIsLive}
                      <StatusBadge state={relay.state} />
                    {/if}
                  </div>

                  <!-- Main broadcast toggle -->
                  <div class="mt-3 flex items-center justify-between gap-3 rounded-lg border border-white/8 bg-zinc-950/55 px-3.5 py-2.5">
                    <label
                      for={switchId}
                      class="min-w-0 flex-1 cursor-pointer text-sm font-medium text-zinc-100"
                    >
                      {t('wizard.pushLabel')}
                    </label>
                    <Toggle
                      id={switchId}
                      size="md"
                      checked={draft.enabled}
                      label={t('wizard.pushToggleAria', {
                        name: relay.name,
                        state: stateText(draft.enabled)
                      })}
                      onchange={(next) => setTargetEnabled(relay, next)}
                    />
                  </div>

                  <!-- Status explanation -->
                  <div class="mt-2.5 flex flex-wrap items-center gap-x-3 gap-y-1.5 text-xs">
                    <span class={bindingOn ? 'font-medium text-emerald-300' : 'text-zinc-400'}>
                      {t('wizard.defaultIs', { state: stateText(bindingOn) })}
                    </span>

                    {#if differsFromDefault && draft.rememberDefault}
                      <span class="inline-flex items-center rounded-md border border-emerald-500/35 bg-emerald-500/12 px-2 py-0.5 text-[11px] font-medium text-emerald-300">
                        {t('wizard.summaryDefaultChange', { state: stateText(draft.enabled) })}
                      </span>
                    {:else if selectedKeyIsLive}
                      {#if differsFromDefault}
                        <span class="inline-flex items-center rounded-md border border-amber-500/35 bg-amber-500/12 px-2 py-0.5 text-[11px] font-medium text-amber-300">
                          {#if hasLiveOvr && draft.enabled === relay.live_override}
                            {t('wizard.liveOverrideActive', { state: stateText(draft.enabled) })}
                          {:else}
                            {t('wizard.liveOverrideBadge')}
                          {/if}
                        </span>
                      {:else if hasLiveOvr}
                        <span class="inline-flex items-center rounded-md border border-sky-500/30 bg-sky-500/10 px-2 py-0.5 text-[11px] font-medium text-sky-200">
                          {t('wizard.willResetToDefault')}
                        </span>
                        <span class="text-zinc-400">
                          {t('wizard.willResetFromOverride', {
                            state: stateText(relay.live_override === true)
                          })}
                        </span>
                      {/if}
                    {:else}
                      {#if differsFromDefault}
                        <span class="inline-flex items-center rounded-md border border-amber-500/35 bg-amber-500/12 px-2 py-0.5 text-[11px] font-medium text-amber-300">
                          {#if hasPendingOvr && draft.enabled === relay.pending_override}
                            {t('wizard.pendingOverrideScheduled', {
                              state: stateText(draft.enabled)
                            })}
                          {:else}
                            {t('wizard.pendingOverrideNew')}
                          {/if}
                        </span>
                        <span class="w-full text-[11px] leading-relaxed text-amber-200/90">
                          {t('wizard.pendingOverrideHint')}
                        </span>
                      {:else if hasPendingOvr}
                        <span class="inline-flex items-center rounded-md border border-sky-500/30 bg-sky-500/10 px-2 py-0.5 text-[11px] font-medium text-sky-200">
                          {t('wizard.willResetToDefault')}
                        </span>
                        <span class="text-zinc-400">
                          {t('wizard.willResetFromOverride', {
                            state: stateText(relay.pending_override === true)
                          })}
                        </span>
                      {/if}
                    {/if}
                  </div>

                  {#if missingSecret}
                    <div class="mt-2.5 flex items-start gap-1.5 rounded-lg border border-sky-500/25 bg-sky-500/10 px-3 py-2 text-xs text-sky-200">
                      <Icon name="info" size={14} class="mt-0.5 shrink-0 text-sky-400" />
                      <span class="leading-relaxed">{t('wizard.oneTimeMissingSecret')}</span>
                    </div>
                  {/if}

                  <!-- Secondary remember default checkbox (only when choice != default) -->
                  {#if differsFromDefault}
                    <div class="mt-3 border-t border-amber-500/20 pt-2.5">
                      <label
                        for={rememberId}
                        class="flex cursor-pointer items-start gap-2.5 rounded-lg px-1 py-0.5 has-[:focus-visible]:ring-2 has-[:focus-visible]:ring-emerald-400/70"
                      >
                        <input
                          id={rememberId}
                          type="checkbox"
                          checked={draft.rememberDefault}
                          aria-label={t('wizard.rememberDefaultAria', {
                            name: relay.name,
                            state: stateText(draft.enabled)
                          })}
                          onchange={(e) =>
                            setTargetRememberDefault(
                              relay,
                              (e.currentTarget as HTMLInputElement).checked
                            )}
                          class="mt-0.5 h-4 w-4 shrink-0 cursor-pointer accent-emerald-500"
                        />
                        <span class="min-w-0">
                          <span class="block text-xs font-medium text-zinc-100">
                            {t('wizard.rememberDefault')}
                          </span>
                          <span class="block text-[11px] text-zinc-400">
                            {t('wizard.rememberDefaultDesc')}
                          </span>
                        </span>
                      </label>
                    </div>
                  {/if}
                </div>
              {/if}
            {/each}
          </div>
        {/if}
      </div>

    <!-- STEP 3: Review & Apply -->
    {:else if step === 3 && selectedKey}
      <div class="space-y-4">
        {#if submitError}
          <div
            role="alert"
            tabindex="-1"
            data-wizard-error
            class="flex items-start gap-2 rounded-xl border border-rose-500/30 bg-rose-500/10 px-4 py-3 text-xs leading-relaxed text-rose-200 focus:outline-none"
          >
            <Icon name="alert" size={15} class="mt-0.5 shrink-0 text-rose-400" />
            <span class="break-words">{submitError}</span>
          </div>
        {/if}

        <div
          class={`rounded-xl border px-4 py-3.5 ${
            selectedKeyIsLive
              ? 'border-emerald-500/30 bg-emerald-500/8'
              : 'border-amber-500/30 bg-amber-500/8'
          }`}
        >
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex min-w-0 flex-wrap items-center gap-2">
              <span class="truncate text-sm font-semibold text-zinc-50">
                {formatKeyLabel(selectedKey)}
              </span>
              <span class="font-mono-num text-xs text-zinc-400">app: {selectedKey.app_name}</span>
            </div>
            {#if selectedKeyIsLive}
              <span class="inline-flex shrink-0 items-center gap-1 rounded-full border border-emerald-500/35 bg-emerald-500/15 px-2.5 py-0.5 text-[11px] font-semibold text-emerald-300">
                <span class="h-1.5 w-1.5 rounded-full bg-emerald-400" aria-hidden="true"></span>
                <span>{t('common.live')}</span>
              </span>
            {:else}
              <span class="inline-flex shrink-0 items-center gap-1 rounded-full border border-amber-500/35 bg-amber-500/15 px-2.5 py-0.5 text-[11px] font-semibold text-amber-200">
                <span class="h-1.5 w-1.5 rounded-full bg-amber-400" aria-hidden="true"></span>
                <span>{t('wizard.statusOffline')}</span>
              </span>
            {/if}
          </div>
          <p class={`mt-2 text-xs leading-relaxed ${selectedKeyIsLive ? 'text-emerald-200/90' : 'text-amber-200/90'}`}>
            {selectedKeyIsLive ? t('wizard.step3LiveNotice') : t('wizard.step3OfflineNotice')}
          </p>
        </div>

        {#if actionableRelays.length > 0 && changedRows.length === 0}
          <div
            role="status"
            class="flex items-start gap-2 rounded-xl border border-white/10 bg-zinc-900/70 px-3.5 py-2.5 text-xs leading-relaxed text-zinc-300"
          >
            <Icon name="info" size={15} class="mt-0.5 shrink-0 text-zinc-400" />
            <span>
              {selectedKeyHasSetup
                ? t('wizard.noChangesHintWithSetup')
                : t('wizard.noChangesHint')}
            </span>
          </div>
        {/if}

        <div class="space-y-2">
          <h3 class="text-xs font-semibold tracking-wide text-zinc-300">
            {t('wizard.step3TargetsHeading', { count: changedRows.length })}
          </h3>
          {#if changedRows.length > 0}
            <ul class="divide-y divide-white/6 overflow-hidden rounded-xl border border-white/10 bg-zinc-900/60">
              {#each changedRows as row (row.relay.id)}
                {const relay = $derived(row.relay)}
                {const bindingOn = $derived(row.bindingOn)}
                {const draft = $derived(row.draft)}
                {const differs = $derived(row.differs)}
                {const hadOverride = $derived(row.existing !== undefined)}
                <li class="flex flex-col gap-2 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
                  <div class="flex min-w-0 items-center gap-2.5">
                    <PlatformIcon platform={relay.platform} size={18} colored />
                    <span class="truncate text-sm font-medium text-zinc-100">{relay.name}</span>
                  </div>

                  <div class="flex flex-wrap items-center gap-1.5 sm:justify-end">
                    <span
                      class={`inline-flex shrink-0 items-center rounded-md border px-2 py-0.5 text-xs font-medium whitespace-nowrap ${
                        differs && !draft.rememberDefault
                          ? 'border-amber-500/35 bg-amber-500/12 text-amber-200'
                          : draft.enabled
                            ? 'border-emerald-500/30 bg-emerald-500/12 text-emerald-200'
                            : 'border-white/12 bg-zinc-800/80 text-zinc-300'
                      }`}
                    >
                      {t('wizard.summaryThisBroadcast', { state: stateText(draft.enabled) })}
                    </span>

                    {#if differs && draft.rememberDefault}
                      <span class="inline-flex shrink-0 items-center rounded-md border border-emerald-500/30 bg-emerald-500/10 px-2 py-0.5 text-[11px] font-medium whitespace-nowrap text-emerald-300">
                        {t('wizard.summaryDefaultChange', { state: stateText(draft.enabled) })}
                      </span>
                    {:else if differs}
                      <span class="inline-flex shrink-0 items-center rounded-md border border-amber-500/30 bg-amber-500/10 px-2 py-0.5 text-[11px] font-medium whitespace-nowrap text-amber-300">
                        {t('wizard.summaryTempOverride', { state: stateText(bindingOn) })}
                      </span>
                    {:else if hadOverride}
                      <span class="inline-flex shrink-0 items-center rounded-md border border-sky-500/30 bg-sky-500/10 px-2 py-0.5 text-[11px] font-medium whitespace-nowrap text-sky-200">
                        {t('wizard.summaryResetDefault')}
                      </span>
                    {:else}
                      <span class="inline-flex shrink-0 items-center rounded-md border border-white/10 bg-zinc-800/70 px-2 py-0.5 text-[11px] font-medium whitespace-nowrap text-zinc-400">
                        {t('wizard.summaryFollowingDefault')}
                      </span>
                    {/if}
                  </div>
                </li>
              {/each}
            </ul>
          {/if}
        </div>

        {#if unchangedRelays.length + unchangedActionableRows.length > 0}
          <div class="space-y-2">
            <h3 class="text-xs font-semibold tracking-wide text-zinc-400">
              {t('wizard.step3UnchangedHeading', {
                count: unchangedRelays.length + unchangedActionableRows.length
              })}
            </h3>
            <ul class="divide-y divide-white/6 overflow-hidden rounded-xl border border-white/8 bg-zinc-950/50">
              {#each unchangedActionableRows as row (row.relay.id)}
                <li class="flex flex-wrap items-center justify-between gap-2 px-4 py-2.5 text-xs text-zinc-400">
                  <div class="flex min-w-0 items-center gap-2">
                    <PlatformIcon platform={row.relay.platform} size={15} colored />
                    <span class="truncate text-zinc-200">{row.relay.name}</span>
                  </div>
                  <div class="flex items-center gap-2">
                    <span class="text-zinc-500">{t('wizard.unchangedKeepingCurrent')}</span>
                    <span class="rounded border border-white/10 bg-zinc-800/70 px-1.5 py-0.5 text-[10px] font-medium text-zinc-400">
                      {t('wizard.summaryUnchanged')}
                    </span>
                  </div>
                </li>
              {/each}
              {#each unchangedRelays as relay (relay.id)}
                <li class="flex flex-wrap items-center justify-between gap-2 px-4 py-2.5 text-xs text-zinc-400">
                  <div class="flex min-w-0 items-center gap-2">
                    <PlatformIcon platform={relay.platform} size={15} colored class="opacity-55" />
                    <span class="truncate">{relay.name}</span>
                  </div>
                  <div class="flex items-center gap-2">
                    <span class="text-zinc-500">
                      {!relay.is_enabled
                        ? t('wizard.globalDisabledTitle')
                        : t('wizard.managedByOther')}
                    </span>
                    <span class="rounded border border-white/10 bg-zinc-800/70 px-1.5 py-0.5 text-[10px] font-medium text-zinc-400">
                      {t('wizard.summaryUnchanged')}
                    </span>
                  </div>
                </li>
              {/each}
            </ul>
          </div>
        {/if}
      </div>
    {/if}
  </div>

  {#snippet footer()}
    <div class="flex w-full items-center justify-between gap-2.5">
      {#if step === 1}
        <button
          type="button"
          onclick={handleClose}
          class="inline-flex min-h-[40px] cursor-pointer items-center justify-center rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:flex-1"
        >
          {t('common.cancel')}
        </button>
        <button
          type="button"
          disabled={!canAdvanceFromStep1}
          onclick={() => goToStep(2)}
          class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1.5 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:cursor-not-allowed disabled:opacity-50 max-sm:flex-1"
        >
          <span>{t('wizard.next')}</span>
          <Icon name="chevron-right" size={16} />
        </button>
      {:else if step === 2}
        <button
          type="button"
          disabled={cancelPlanBusy}
          onclick={() => goToStep(1)}
          class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-50 max-sm:flex-1"
        >
          <Icon name="chevron-left" size={16} />
          <span>{t('wizard.back')}</span>
        </button>
        {#if !relaysLoading && !relaysError && actionableRelays.length === 0}
          <button
            type="button"
            disabled={cancelPlanBusy}
            onclick={handleClose}
            class="inline-flex min-h-[40px] cursor-pointer items-center justify-center rounded-xl border border-white/12 bg-zinc-800 px-4 text-sm font-medium text-zinc-100 transition-colors hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-50 max-sm:flex-1"
          >
            {t('wizard.close')}
          </button>
        {:else}
          <button
            type="button"
            disabled={!canAdvanceFromStep2 || cancelPlanBusy}
            onclick={() => goToStep(3)}
            class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1.5 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:cursor-not-allowed disabled:opacity-50 max-sm:flex-1"
          >
            <span>{t('wizard.next')}</span>
            <Icon name="chevron-right" size={16} />
          </button>
        {/if}
      {:else}
        <button
          type="button"
          disabled={submitting}
          onclick={() => goToStep(2)}
          class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-50 max-sm:flex-1"
        >
          <Icon name="chevron-left" size={16} />
          <span>{t('wizard.back')}</span>
        </button>
        <button
          type="button"
          disabled={
            submitting || cancelPlanBusy || actionableRelays.length === 0 || changedRows.length === 0
          }
          onclick={handleApply}
          class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:cursor-not-allowed disabled:opacity-60 max-sm:flex-1"
        >
          {#if submitting}
            <Icon name="spinner" size={16} />
            <span>{t('wizard.applying')}</span>
          {:else}
            <span>{t('wizard.apply')}</span>
          {/if}
        </button>
      {/if}
    </div>
  {/snippet}
</Modal>
