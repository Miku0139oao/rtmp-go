<script lang="ts">
  import { onMount, tick, untrack } from 'svelte';
  import { api, ApiError } from '../lib/api';
  import {
    clearedPlanSummary,
    formatSetupSummaryCounts,
    getPlanSummary,
    notifyCancelPlanResult,
    revertibleRelays,
    streamKeyLabel as formatKeyLabel
  } from '../lib/broadcastPlan';
  import BroadcastWizard from '../lib/components/BroadcastWizard.svelte';
  import CancelPlanButton from '../lib/components/CancelPlanButton.svelte';
  import Card from '../lib/components/Card.svelte';
  import ConfirmDialog from '../lib/components/ConfirmDialog.svelte';
  import CopyButton from '../lib/components/CopyButton.svelte';
  import Icon from '../lib/components/Icon.svelte';
  import Modal from '../lib/components/Modal.svelte';
  import PlatformBadge from '../lib/components/PlatformBadge.svelte';
  import PlatformIcon from '../lib/components/PlatformIcon.svelte';
  import StatusBadge from '../lib/components/StatusBadge.svelte';
  import Toggle from '../lib/components/Toggle.svelte';
  import {
    buildServerUrls,
    computeGraceRemainingSeconds,
    formatBitrate,
    formatBytes,
    generateStreamKey,
    maskSecret,
    relayErrorHint,
    validateAppName,
    validateRtmpUrl
  } from '../lib/format';
  import { t, tPlural } from '../lib/i18n/index.svelte';
  import { authStore } from '../lib/stores/auth.svelte';
  import { relaysStore } from '../lib/stores/relays.svelte';
  import { statsStore } from '../lib/stores/stats.svelte';
  import { streamsStore } from '../lib/stores/streams.svelte';
  import { toast } from '../lib/stores/toast.svelte';
  import {
    PLATFORM_PRESETS,
    getPlatformDefaultName,
    getPlatformLabel,
    getRelayErrorClassBadge,
    getRelayStateMeta,
    type BroadcastPlanResponse,
    type Platform,
    type Relay,
    type RelayState,
    type ServerInfo,
    type StreamKey,
    type User
  } from '../lib/types';

  // Server info (used to build per-key OBS ingest URLs)
  let serverInfo = $state<ServerInfo | null>(null);
  let serverInfoLoading = $state(true);
  let serverInfoError = $state<string | null>(null);

  // Relay targets (primary entity)
  let relays = $state<Relay[]>([]);
  let relaysLoading = $state(true);
  let relaysError = $state<string | null>(null);

  // Stream keys (secondary entity)
  let keys = $state<StreamKey[]>([]);
  let keysLoading = $state(true);
  let keysError = $state<string | null>(null);
  let revealedKeyIds = $state<Record<number, boolean>>({});
  let keyTogglePendingIds = $state<Record<number, boolean>>({});

  // Per-key relay views for offline keys (carries pending_override & effective state)
  let perKeyRelays = $state<Record<number, Relay[]>>({});
  let pendingClearIds = $state<Record<string, boolean>>({});
  let wizardOpen = $state(false);
  let wizardKeyId = $state<number | null>(null);
  let destroyed = false;
  // Set when the wizard is opened from a key card's edit button; if applying
  // clears the setup strip (and its edit button), focus moves to the key card
  // instead of falling back to <body>.
  let focusKeyAfterWizardRefresh: number | null = null;

  // Admin user list for owner selector & display
  let users = $state<User[]>([]);

  // Monotonic request counters so slow earlier responses never overwrite newer state
  let relaysRequestSeq = 0;
  let keysRequestSeq = 0;
  let perKeyRequestSeq = 0;

  // Revealed secrets with 30s auto-hide timers
  let revealedSecrets = $state<Record<number, string>>({});
  let secretLoadingIds = $state<Record<number, boolean>>({});
  const secretTimers = new Map<number, ReturnType<typeof setTimeout>>();
  const keySecretTimers = new Map<number, ReturnType<typeof setTimeout>>();

  // Create / Edit Relay modal state
  let relayModalOpen = $state(false);
  let editingRelay = $state<Relay | null>(null);
  let relayPlatform = $state<Platform>('youtube');
  let relayName = $state('');
  let relayUrl = $state('');
  let relaySecret = $state('');
  let relayShowSecret = $state(false);
  let relayEnabled = $state(true);
  let relayOneTime = $state(false);
  let relayOneTimeTouched = $state(false);
  let relayNameTouched = $state(false);
  let relayOwnerId = $state('');
  let relayCreateKeyIds = $state<number[]>([]);
  let relayFormError = $state<string | null>(null);
  let relayUrlError = $state<string | null>(null);
  let relaySubmitting = $state(false);

  // Select stream keys modal state (per relay target)
  let bindingTargetRelay = $state<Relay | null>(null);
  let bindingSelectedKeyIds = $state<number[]>([]);
  let bindingError = $state<string | null>(null);
  let bindingSubmitting = $state(false);
  let bindingConfirmRemoveLive = $state(false);
  let bindingLoading = $state(false);
  let bindingRequestSeq = 0;

  // One-time secret modal state
  let secretModalRelay = $state<Relay | null>(null);
  let secretModalValue = $state('');
  let secretModalShow = $state(false);
  let secretModalError = $state<string | null>(null);
  let secretModalSubmitting = $state(false);

  // Create / Edit Stream Key modal state
  let keyModalOpen = $state(false);
  let editingKey = $state<StreamKey | null>(null);
  let keyAppName = $state('live');
  let keyTitle = $state('');
  let keyCustomSecret = $state('');
  let keyEnabled = $state(true);
  let keyRecordEnabled = $state(true);
  let keyOwnerId = $state('');
  let keyFormError = $state<string | null>(null);
  let keySubmitting = $state(false);

  // Delete / disable confirm dialogs
  let deleteRelayTarget = $state<Relay | null>(null);
  let deletingRelay = $state(false);
  let deleteKeyTarget = $state<StreamKey | null>(null);
  let deletingKey = $state(false);
  let disableKeyTarget = $state<StreamKey | null>(null);

  // Live stream map reactive from WS updates
  const liveStreamByKeyId = $derived.by(() => {
    const map = new Map<number, (typeof streamsStore.items)[number]>();
    for (const s of streamsStore.items) {
      map.set(s.stream_key_id, s);
    }
    return map;
  });

  const keyById = $derived.by(() => {
    const map = new Map<number, StreamKey>();
    for (const k of keys) {
      map.set(k.id, k);
    }
    return map;
  });

  const userById = $derived.by(() => {
    const map = new Map<number, User>();
    for (const u of users) {
      map.set(u.id, u);
    }
    return map;
  });

  function boundKeyIds(relay: Relay): number[] {
    return Array.isArray(relay.bound_stream_key_ids) ? relay.bound_stream_key_ids : [];
  }

  function canManageRelay(relay: Relay): boolean {
    return authStore.isAdmin || relay.user_id === (authStore.user?.id ?? -1);
  }

  let nowMs = $state(statsStore.serverNowMs);

  function isKeyLive(item: StreamKey): boolean {
    return item.is_enabled && (liveStreamByKeyId.has(item.id) || item.is_live);
  }

  function reconnectingStreamForKey(keyId: number) {
    const stream = liveStreamByKeyId.get(keyId);
    return stream?.state === 'reconnecting' ? stream : null;
  }

  function formatReconnectingBadge(graceUntil: string | undefined): string {
    const remaining = computeGraceRemainingSeconds(graceUntil, nowMs);
    return remaining !== null
      ? t('streams.stateReconnectingCountdown', { seconds: remaining })
      : t('streams.stateReconnecting');
  }

  function visibleBoundKeys(relay: Relay): StreamKey[] {
    const list: StreamKey[] = [];
    for (const id of boundKeyIds(relay)) {
      const k = keyById.get(id);
      if (k) list.push(k);
    }
    return list;
  }

  function hiddenBoundKeyCount(relay: Relay): number {
    let count = 0;
    for (const id of boundKeyIds(relay)) {
      if (!keyById.has(id)) count += 1;
    }
    return count;
  }

  function formatBoundKeysSummary(relay: Relay): string {
    const visible = visibleBoundKeys(relay).map((k) => formatKeyLabel(k));
    const hidden = hiddenBoundKeyCount(relay);
    const sep = t('common.listSeparator');
    if (visible.length > 0 && hidden > 0) {
      return tPlural(hidden, 'targets.boundSummaryMore_one', 'targets.boundSummaryMore_other', {
        keys: visible.join(sep)
      });
    }
    if (visible.length > 0) {
      return visible.join(sep);
    }
    if (hidden > 0) {
      return tPlural(
        hidden,
        'targets.boundSummaryHiddenOnly_one',
        'targets.boundSummaryHiddenOnly_other'
      );
    }
    return '';
  }

  function liveBoundKeyIds(relay: Relay): number[] {
    return boundKeyIds(relay).filter((id) => {
      const k = keyById.get(id);
      if (k) return isKeyLive(k);
      return liveStreamByKeyId.has(id);
    });
  }

  function liveBoundKeysLabel(ids: number[]): string {
    return ids
      .map((id) => {
        const k = keyById.get(id);
        if (k) return formatKeyLabel(k);
        const live = liveStreamByKeyId.get(id);
        if (live) return live.title || maskSecret(live.stream_key);
        return t('common.keyFallbackLabel', { id });
      })
      .join(t('common.listSeparator'));
  }

  function mergeRelayRuntime(r: Relay, runtime: Relay): Relay {
    return {
      ...r,
      state: runtime.state,
      active_stream_key_id:
        runtime.active_stream_key_id !== undefined
          ? runtime.active_stream_key_id
          : r.active_stream_key_id,
      preferred_stream_key_id:
        runtime.preferred_stream_key_id !== undefined
          ? runtime.preferred_stream_key_id
          : r.preferred_stream_key_id,
      dropped_frames: runtime.dropped_frames,
      reconnect_count: runtime.reconnect_count,
      last_error: runtime.last_error,
      last_error_class: runtime.last_error_class ?? '',
      retry_exhausted: runtime.retry_exhausted ?? false,
      bytes_sent: runtime.bytes_sent,
      bitrate_kbps: runtime.bitrate_kbps,
      queue_len: runtime.queue_len
    };
  }

  function standbyTooltipForRelay(relay: Relay): string {
    const ownerId = relay.active_stream_key_id;
    if (typeof ownerId === 'number') {
      const k = keyById.get(ownerId);
      if (k) return t('streams.standbyHint', { key: formatKeyLabel(k) });
      const live = liveStreamByKeyId.get(ownerId);
      if (live) return t('streams.standbyHint', { key: live.title || maskSecret(live.stream_key) });
    }
    return t('streams.standbyHintUnknownKey');
  }

  // Merge live WS relay runtime stats from the current owner stream key
  // (preferring active_stream_key_id, otherwise the first live bound key whose
  // runtime is not standby/disabled; if every live bound key has the target
  // switched off, merge its disabled runtime). Config fields always come from
  // the REST row so a slightly older WS tick never reverts edits, while
  // active/preferred key ids stay fresh from WS updates.
  const displayRelays = $derived.by(() => {
    if (liveStreamByKeyId.size === 0) return relays;
    return relays.map((r) => {
      if (!r.is_enabled) return r;
      const activeId = r.active_stream_key_id;
      if (typeof activeId === 'number') {
        const activeLive = liveStreamByKeyId.get(activeId);
        const activeRuntime = activeLive?.relays.find((lr) => lr.id === r.id);
        if (
          activeRuntime &&
          activeRuntime.state !== 'standby' &&
          activeRuntime.state !== 'disabled'
        ) {
          return mergeRelayRuntime(r, activeRuntime);
        }
      }
      const sortedIds = [...boundKeyIds(r)].sort((a, b) => a - b);
      let fallbackStandby: Relay | null = null;
      let fallbackDisabled: Relay | null = null;
      for (const keyId of sortedIds) {
        const live = liveStreamByKeyId.get(keyId);
        if (!live) continue;
        const runtime = live.relays.find((lr) => lr.id === r.id);
        if (!runtime) continue;
        if (runtime.state !== 'standby' && runtime.state !== 'disabled') {
          return mergeRelayRuntime(r, runtime);
        }
        if (runtime.state === 'standby' && !fallbackStandby) {
          fallbackStandby = runtime;
        } else if (runtime.state === 'disabled' && !fallbackDisabled) {
          fallbackDisabled = runtime;
        }
      }
      if (fallbackStandby) {
        return {
          ...r,
          active_stream_key_id:
            fallbackStandby.active_stream_key_id !== undefined
              ? fallbackStandby.active_stream_key_id
              : r.active_stream_key_id,
          preferred_stream_key_id:
            fallbackStandby.preferred_stream_key_id !== undefined
              ? fallbackStandby.preferred_stream_key_id
              : r.preferred_stream_key_id
        };
      }
      if (fallbackDisabled) {
        // Every live bound key has this target switched off (persistent binding
        // or live override): take the authoritative disabled runtime so the
        // card does not keep stale connected/offline state and counters.
        return {
          ...mergeRelayRuntime(r, fallbackDisabled),
          active_stream_key_id: null
        };
      }
      return r;
    });
  });

  // Reverse lookup: relays applied to each stream key (read-only chips)
  const relaysByKeyId = $derived.by(() => {
    const map = new Map<number, Relay[]>();
    for (const relay of displayRelays) {
      for (const keyId of boundKeyIds(relay)) {
        const bucket = map.get(keyId);
        if (bucket) {
          bucket.push(relay);
        } else {
          map.set(keyId, [relay]);
        }
      }
    }
    return map;
  });

  function getPerKeyRelay(keyId: number, relayId: number): Relay | undefined {
    const live = liveStreamByKeyId.get(keyId);
    if (live) {
      const runtime = live.relays.find((lr) => lr.id === relayId);
      if (runtime) return runtime;
    }
    return perKeyRelays[keyId]?.find((lr) => lr.id === relayId);
  }

  function isClearingPending(keyId: number, relayId: number): boolean {
    return Boolean(pendingClearIds[`${keyId}:${relayId}`]);
  }

  // Chips on a key card show that key's own relay state: when a key is offline
  // it uses the per-key view so pending_override is reflected accurately.
  function relayStateForKey(keyId: number, relay: Relay, keyLive: boolean): RelayState {
    const perKey = getPerKeyRelay(keyId, relay.id);
    if (perKey && keyLive) return perKey.state;
    if (!relay.is_enabled) return 'disabled';
    if (perKey) return perKey.state;
    const binding = (relay.bindings ?? []).find((b) => b.stream_key_id === keyId);
    if (binding && !binding.is_enabled) return 'disabled';
    if (relay.is_one_time && relay.stream_secret === '') return 'awaiting_secret';
    if (liveStreamByKeyId.has(keyId) || keyLive) return 'connecting';
    return 'offline';
  }

  // Create / Edit Relay derived flags
  const editingOneTimeWithoutSecret = $derived(
    Boolean(editingRelay && editingRelay.is_one_time && editingRelay.stream_secret === '')
  );

  const relaySecretRequired = $derived(
    (!editingRelay && !relayOneTime) || (editingOneTimeWithoutSecret && !relayOneTime)
  );

  const createRelayHasLiveSelection = $derived.by(() => {
    if (editingRelay || !relayEnabled) return false;
    if (relayOneTime && !relaySecret.trim()) return false;
    return relayCreateKeyIds.some((id) => {
      const k = keyById.get(id);
      return k ? isKeyLive(k) : false;
    });
  });

  // Select Stream Keys modal derived state
  const bindingTargetCanManage = $derived(
    bindingTargetRelay ? canManageRelay(bindingTargetRelay) : false
  );

  // Keys a caller may toggle in the select-keys modal for one target.
  function bindingCandidatesFor(target: Relay, keyList: StreamKey[]): StreamKey[] {
    const myId = authStore.user?.id ?? -1;
    if (authStore.isAdmin) return keyList;
    if (canManageRelay(target)) {
      return keyList.filter((k) => k.user_id === myId);
    }
    // Foreign target: non-admin can only see & uncheck their own currently bound keys
    const boundSet = new Set(boundKeyIds(target));
    return keyList.filter((k) => k.user_id === myId && boundSet.has(k.id));
  }

  const bindingCandidateKeys = $derived.by(() => {
    const target = bindingTargetRelay;
    if (!target) return [] as StreamKey[];
    return bindingCandidatesFor(target, keys);
  });

  const bindingCandidateKeyIds = $derived(new Set(bindingCandidateKeys.map((k) => k.id)));

  const bindingRemovedLiveKeys = $derived.by(() => {
    const target = bindingTargetRelay;
    if (!target) return [] as StreamKey[];
    const boundSet = new Set(boundKeyIds(target));
    const selectedSet = new Set(bindingSelectedKeyIds);
    return bindingCandidateKeys.filter(
      (k) => boundSet.has(k.id) && !selectedSet.has(k.id) && isKeyLive(k)
    );
  });

  const bindingHiddenKeyCount = $derived(
    bindingTargetRelay ? hiddenBoundKeyCount(bindingTargetRelay) : 0
  );

  // One-time secret modal derived state
  const secretModalLiveBoundIds = $derived(
    secretModalRelay ? liveBoundKeyIds(secretModalRelay) : []
  );
  const secretModalHasAnyLive = $derived(secretModalLiveBoundIds.length > 0);

  // Edit stream key live-disconnect warning
  const editingKeyWillDisconnect = $derived.by(() => {
    if (!editingKey || !isKeyLive(editingKey)) return false;
    const trimmedSecret = keyCustomSecret.trim();
    const secretChanged = trimmedSecret !== '' && trimmedSecret !== editingKey.stream_key;
    const appChanged = keyAppName.trim() !== editingKey.app_name;
    return secretChanged || appChanged || !keyEnabled;
  });

  const noIngestListener = $derived(
    Boolean(serverInfo && !serverInfo.rtmp_enabled && !serverInfo.rtmps_enabled)
  );

  const serverRecordDisabled = $derived(serverInfo !== null && !serverInfo.record_enabled);

  // Secret reveal helpers
  function clearAllRevealedSecrets() {
    for (const timer of secretTimers.values()) {
      clearTimeout(timer);
    }
    secretTimers.clear();
    revealedSecrets = {};
  }

  function clearAllKeySecretTimers() {
    for (const timer of keySecretTimers.values()) {
      clearTimeout(timer);
    }
    keySecretTimers.clear();
    revealedKeyIds = {};
  }

  function hideSecret(relayId: number) {
    const timer = secretTimers.get(relayId);
    if (timer) {
      clearTimeout(timer);
      secretTimers.delete(relayId);
    }
    if (relayId in revealedSecrets) {
      const next = { ...revealedSecrets };
      delete next[relayId];
      revealedSecrets = next;
    }
  }

  function hideKeySecret(keyId: number) {
    const timer = keySecretTimers.get(keyId);
    if (timer) {
      clearTimeout(timer);
      keySecretTimers.delete(keyId);
    }
    if (revealedKeyIds[keyId]) {
      const next = { ...revealedKeyIds };
      delete next[keyId];
      revealedKeyIds = next;
    }
  }

  function toggleRevealKeySecret(keyId: number) {
    if (revealedKeyIds[keyId]) {
      hideKeySecret(keyId);
      return;
    }
    revealedKeyIds = { ...revealedKeyIds, [keyId]: true };
    const existing = keySecretTimers.get(keyId);
    if (existing) clearTimeout(existing);
    const timer = setTimeout(() => hideKeySecret(keyId), 30_000);
    keySecretTimers.set(keyId, timer);
  }

  async function toggleRevealSecret(relay: Relay) {
    if (!canManageRelay(relay)) return;
    if (relay.id in revealedSecrets) {
      hideSecret(relay.id);
      return;
    }
    if (relay.stream_secret === '') return;
    secretLoadingIds = { ...secretLoadingIds, [relay.id]: true };
    try {
      const fullSecret = await relaysStore.revealSecret(relay.id);
      if (!fullSecret) {
        hideSecret(relay.id);
        await refreshAll();
        return;
      }
      revealedSecrets = { ...revealedSecrets, [relay.id]: fullSecret };
      const existing = secretTimers.get(relay.id);
      if (existing) clearTimeout(existing);
      const timer = setTimeout(() => hideSecret(relay.id), 30_000);
      secretTimers.set(relay.id, timer);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('targets.errRevealSecret'));
    } finally {
      const next = { ...secretLoadingIds };
      delete next[relay.id];
      secretLoadingIds = next;
    }
  }

  // Data loaders
  async function loadServerInfo() {
    serverInfoLoading = true;
    serverInfoError = null;
    try {
      serverInfo = await api.getServerInfo();
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) return;
      serverInfoError = err instanceof Error ? err.message : t('targets.errLoadServerInfo');
    } finally {
      serverInfoLoading = false;
    }
  }

  async function loadRelays(): Promise<Relay[] | null> {
    const seq = ++relaysRequestSeq;
    if (relays.length === 0) relaysLoading = true;
    relaysError = null;
    try {
      const res = await api.listAllRelays();
      if (seq !== relaysRequestSeq) return null;
      const nextRelays = Array.isArray(res.relays) ? res.relays : [];
      for (const r of nextRelays) {
        if (r.stream_secret === '' || !canManageRelay(r)) {
          hideSecret(r.id);
        }
      }
      const nextIds = new Set(nextRelays.map((r) => r.id));
      for (const id of Object.keys(revealedSecrets)) {
        const num = Number(id);
        if (!nextIds.has(num)) hideSecret(num);
      }
      relays = nextRelays;
      return nextRelays;
    } catch (err) {
      if (seq !== relaysRequestSeq) return null;
      if (err instanceof ApiError && err.status === 401) return null;
      relaysError = err instanceof Error ? err.message : t('targets.errLoadRelays');
      return null;
    } finally {
      if (seq === relaysRequestSeq) {
        relaysLoading = false;
      }
    }
  }

  async function loadKeys(): Promise<StreamKey[] | null> {
    const seq = ++keysRequestSeq;
    if (keys.length === 0) keysLoading = true;
    keysError = null;
    try {
      const res = await api.listStreamKeys();
      if (seq !== keysRequestSeq) return null;
      const nextKeys = Array.isArray(res.stream_keys) ? res.stream_keys : [];
      const nextIds = new Set(nextKeys.map((k) => k.id));
      for (const id of Object.keys(revealedKeyIds)) {
        const num = Number(id);
        if (!nextIds.has(num)) hideKeySecret(num);
      }
      keys = nextKeys;
      return nextKeys;
    } catch (err) {
      if (seq !== keysRequestSeq) return null;
      if (err instanceof ApiError && err.status === 401) return null;
      keysError = err instanceof Error ? err.message : t('targets.errLoadKeys');
      return null;
    } finally {
      if (seq === keysRequestSeq) {
        keysLoading = false;
      }
    }
  }

  async function loadUsersIfAdmin() {
    if (!authStore.isAdmin) return;
    try {
      const res = await api.listUsers();
      users = Array.isArray(res.users) ? res.users : [];
    } catch {
      // Non-blocking fallback: owner selector simply stays empty
    }
  }

  async function loadPerKeyRelays(keyList: StreamKey[], relayList: Relay[]) {
    if (destroyed) return;
    const seq = ++perKeyRequestSeq;
    const boundIdSet = new Set<number>();
    for (const r of relayList) {
      for (const id of boundKeyIds(r)) {
        boundIdSet.add(id);
      }
    }
    // Fetch per-key relay state only for offline bound keys with an active
    // broadcast setup (overrides or revertible default changes).
    const targetKeys = keyList.filter((k) => {
      if (!boundIdSet.has(k.id) || liveStreamByKeyId.has(k.id)) return false;
      const summary = getPlanSummary(k);
      return (
        summary.pending_overrides > 0 ||
        summary.live_overrides > 0 ||
        summary.revertible_defaults > 0
      );
    });
    const targetIds = new Set(targetKeys.map((k) => k.id));
    if (targetKeys.length === 0) {
      if (!destroyed && seq === perKeyRequestSeq) {
        perKeyRelays = {};
      }
      return;
    }

    const entries = await Promise.all(
      targetKeys.map(async (k) => {
        try {
          const res = await api.listRelays(k.id);
          return [k.id, Array.isArray(res.relays) ? res.relays : []] as const;
        } catch {
          return null;
        }
      })
    );
    if (destroyed || seq !== perKeyRequestSeq) return;
    const next: Record<number, Relay[]> = {};
    for (const existingIdStr of Object.keys(perKeyRelays)) {
      const existingId = Number(existingIdStr);
      if (targetIds.has(existingId)) {
        next[existingId] = perKeyRelays[existingId];
      }
    }
    for (const entry of entries) {
      if (!entry) continue;
      if (targetIds.has(entry[0])) {
        next[entry[0]] = entry[1];
      }
    }
    perKeyRelays = next;
  }

  async function refreshAll() {
    if (destroyed) return;
    const [nextRelays, nextKeys] = await Promise.all([
      loadRelays(),
      loadKeys(),
      streamsStore.fetch()
    ]);
    if (destroyed || (nextRelays === null && nextKeys === null)) return;
    // Reconcile per-key relay detail with whatever did load, so a plan cleared
    // by a successful loadKeys is not hidden by a failed loadRelays (and vice
    // versa).
    await loadPerKeyRelays(nextKeys ?? keys, nextRelays ?? relays);
    const focusKeyId = focusKeyAfterWizardRefresh;
    if (focusKeyId !== null) {
      focusKeyAfterWizardRefresh = null;
      await tick();
      const active = document.activeElement;
      if (active === null || active === document.body) {
        document.querySelector<HTMLElement>(`[data-key-card="${focusKeyId}"]`)?.focus();
      }
    }
  }

  onMount(() => {
    loadServerInfo();
    loadUsersIfAdmin();
    void refreshAll();
    // RTMPS may come up later (background certificate retry); poll server-info
    // while no ingest listener is active yet.
    const serverInfoTimer = setInterval(() => {
      if (
        !serverInfoLoading &&
        (serverInfo === null || (!serverInfo.rtmp_enabled && !serverInfo.rtmps_enabled))
      ) {
        loadServerInfo();
      }
    }, 15_000);
    const nowTimer = setInterval(() => {
      nowMs = statsStore.serverNowMs;
    }, 1000);
    return () => {
      destroyed = true;
      clearInterval(serverInfoTimer);
      clearInterval(nowTimer);
      clearAllRevealedSecrets();
      clearAllKeySecretTimers();
    };
  });

  $effect(() => {
    nowMs = statsStore.serverNowMs;
  });

  // Apply or cancel broadcast setups from anywhere in the app (including the
  // wizard's global toast when it outlives the page that opened the wizard):
  // reload keys and relays so the setup strips and counts stay current.
  let seenPlanVersion = relaysStore.planVersion;
  $effect(() => {
    const version = relaysStore.planVersion;
    if (version === seenPlanVersion) return;
    seenPlanVersion = version;
    if (destroyed) return;
    untrack(() => {
      void refreshAll();
    });
  });

  // When any live stream ends or restarts with a new stream id, reload relays
  // and keys so server-side state changes (e.g. a one-time stream's secret
  // clearing back to awaiting_secret) appear automatically without reading
  // relays/keys inside this $effect.
  let prevLiveStreams = new Map<number, number>();
  $effect(() => {
    const current = new Map<number, number>();
    for (const s of streamsStore.items) {
      current.set(s.id, s.stream_key_id);
    }
    const endedKeyIds: number[] = [];
    for (const [streamId, keyId] of prevLiveStreams.entries()) {
      if (!current.has(streamId)) {
        endedKeyIds.push(keyId);
      }
    }
    prevLiveStreams = current;
    if (endedKeyIds.length > 0) {
      const endedSet = new Set(endedKeyIds);
      untrack(() => {
        for (const r of relays) {
          if (boundKeyIds(r).some((id) => endedSet.has(id))) {
            hideSecret(r.id);
          }
        }
        void refreshAll();
      });
    }
  });

  // Preferred OBS server URL for a stream key (RTMPS > RTMP)
  function getPreferredObsServer(
    appName: string
  ): { protocol: 'RTMPS' | 'RTMP'; url: string } | null {
    if (!serverInfo) return null;
    const urls = buildServerUrls(serverInfo, appName);
    if (urls.rtmps) return { protocol: 'RTMPS', url: urls.rtmps };
    if (urls.rtmp) return { protocol: 'RTMP', url: urls.rtmp };
    return null;
  }

  function platformIconWellClass(platform: Platform, selected: boolean): string {
    const base = selected ? 'border-white/15 bg-zinc-950/85' : 'border-white/8 bg-zinc-950/60';
    switch (platform) {
      case 'douyin':
        return selected ? 'border-cyan-400/35 bg-gradient-to-br from-cyan-500/15 to-rose-500/15' : base;
      case 'bilibili':
        return selected ? 'border-sky-400/35 bg-sky-500/15' : base;
      case 'youtube':
        return selected ? 'border-rose-500/35 bg-rose-500/15' : base;
      case 'twitch':
        return selected ? 'border-violet-400/35 bg-violet-500/15' : base;
      case 'facebook':
        return selected ? 'border-blue-400/35 bg-blue-500/15' : base;
      default:
        return base;
    }
  }

  // Relay actions
  function applyPreset(platform: Platform) {
    relayPlatform = platform;
    relayUrlError = null;
    if (!editingRelay && !relayOneTimeTouched) {
      relayOneTime = platform === 'facebook';
    }
    const preset = PLATFORM_PRESETS.find((p) => p.id === platform);
    if (!preset) return;
    if (platform === 'custom') {
      if (!editingRelay) {
        relayUrl = '';
        if (!relayNameTouched) relayName = '';
      }
    } else {
      relayUrl = preset.defaultUrl;
      if (!editingRelay && !relayNameTouched) {
        relayName = getPlatformDefaultName(platform);
      }
    }
  }

  function openCreateRelayModal() {
    editingRelay = null;
    relayPlatform = 'youtube';
    const preset = PLATFORM_PRESETS.find((p) => p.id === 'youtube');
    relayName = getPlatformDefaultName('youtube');
    relayUrl = preset?.defaultUrl ?? '';
    relaySecret = '';
    relayShowSecret = false;
    relayEnabled = true;
    relayOneTime = false;
    relayOneTimeTouched = false;
    relayNameTouched = false;
    relayOwnerId = authStore.user ? String(authStore.user.id) : '';
    // Default check the only accessible key; leave unchecked when multiple exist
    relayCreateKeyIds = keys.length === 1 ? [keys[0].id] : [];
    relayFormError = null;
    relayUrlError = null;
    relayModalOpen = true;
  }

  function openEditRelayModal(relay: Relay) {
    if (!canManageRelay(relay)) return;
    editingRelay = relay;
    relayPlatform = relay.platform;
    relayName = relay.name;
    relayUrl = relay.rtmp_url;
    relaySecret = '';
    relayShowSecret = false;
    relayEnabled = relay.is_enabled;
    relayOneTime = relay.is_one_time;
    relayOneTimeTouched = true;
    relayNameTouched = true;
    relayOwnerId = String(relay.user_id);
    relayCreateKeyIds = [];
    relayFormError = null;
    relayUrlError = null;
    relayModalOpen = true;
  }

  function toggleCreateRelayKey(keyId: number) {
    if (relayCreateKeyIds.includes(keyId)) {
      relayCreateKeyIds = relayCreateKeyIds.filter((id) => id !== keyId);
    } else {
      relayCreateKeyIds = [...relayCreateKeyIds, keyId];
    }
  }

  async function submitRelayForm(event: SubmitEvent) {
    event.preventDefault();
    relayFormError = null;
    relayUrlError = null;

    const trimmedName = relayName.trim();
    if (!trimmedName) {
      relayFormError = t('targets.errRelayNameRequired');
      return;
    }

    const urlErr = validateRtmpUrl(relayUrl);
    if (urlErr) {
      relayUrlError = urlErr;
      return;
    }

    if (relaySecretRequired && !relaySecret.trim()) {
      relayFormError =
        editingOneTimeWithoutSecret && !relayOneTime
          ? t('targets.errSecretRequiredDisableOneTime')
          : t('targets.errSecretRequired');
      return;
    }

    relaySubmitting = true;
    try {
      if (editingRelay) {
        const payload: {
          platform: Platform;
          name: string;
          rtmp_url: string;
          is_enabled: boolean;
          is_one_time: boolean;
          stream_secret?: string;
        } = {
          platform: relayPlatform,
          name: trimmedName,
          rtmp_url: relayUrl.trim(),
          is_enabled: relayEnabled,
          is_one_time: relayOneTime
        };
        if (relaySecret.trim()) {
          payload.stream_secret = relaySecret.trim();
        }
        const res = await api.updateRelay(editingRelay.id, payload);
        relaysRequestSeq += 1;
        relays = relays.map((r) => (r.id === res.relay.id ? { ...r, ...res.relay } : r));
        streamsStore.updateRelay(res.relay);
        hideSecret(editingRelay.id);
        toast.success(t('targets.toastRelayUpdated', { name: trimmedName }));
        relayModalOpen = false;
        await refreshAll();
      } else {
        const selectedKeyIds = [...new Set(relayCreateKeyIds)].filter((id) => keyById.has(id));
        const payload: {
          platform: Platform;
          name: string;
          rtmp_url: string;
          stream_secret?: string;
          is_enabled?: boolean;
          is_one_time?: boolean;
          stream_key_ids?: number[];
          user_id?: number;
        } = {
          platform: relayPlatform,
          name: trimmedName,
          rtmp_url: relayUrl.trim(),
          stream_secret: relaySecret.trim(),
          is_enabled: relayEnabled,
          is_one_time: relayOneTime,
          stream_key_ids: selectedKeyIds
        };
        if (authStore.isAdmin && relayOwnerId) {
          const parsed = Number(relayOwnerId);
          if (Number.isInteger(parsed) && parsed > 0 && parsed !== (authStore.user?.id ?? -1)) {
            payload.user_id = parsed;
          }
        }
        const res = await api.createRelayStandalone(payload);
        relaysRequestSeq += 1;
        relays = [...relays, res.relay].sort((a, b) => a.id - b.id);
        toast.success(
          selectedKeyIds.length > 0
            ? tPlural(
                selectedKeyIds.length,
                'targets.toastRelayCreatedWithKeys_one',
                'targets.toastRelayCreatedWithKeys_other',
                { name: trimmedName }
              )
            : t('targets.toastRelayCreated', { name: trimmedName })
        );
        relayModalOpen = false;
        await refreshAll();
      }
    } catch (err) {
      relayFormError = err instanceof Error ? err.message : t('targets.errSaveRelay');
    } finally {
      relaySubmitting = false;
    }
  }

  async function handleToggleRelay(relay: Relay, nextEnabled: boolean) {
    if (!canManageRelay(relay)) return;
    try {
      const updated = await relaysStore.toggle(relay.id, nextEnabled);
      relaysRequestSeq += 1;
      relays = relays.map((r) => (r.id === updated.id ? { ...r, ...updated } : r));
      toast.success(
        updated.is_enabled
          ? t('targets.toastRelayEnabled', { name: relay.name })
          : t('targets.toastRelayDisabled', { name: relay.name })
      );
      await refreshAll();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('targets.toastToggleRelayFailed'));
    }
  }

  async function handleToggleBinding(relay: Relay, key: StreamKey, nextEnabled: boolean) {
    if (!canManageRelay(relay) || relaysStore.isSettingBinding(relay.id, key.id)) return;
    try {
      const updated = await relaysStore.setBindingEnabled(relay.id, key.id, nextEnabled);
      relaysRequestSeq += 1;
      relays = relays.map((r) => (r.id === updated.id ? { ...r, ...updated } : r));
      const keyLabel = formatKeyLabel(key);
      toast.success(
        nextEnabled
          ? t('targets.toastBindingEnabled', { key: keyLabel, relay: relay.name })
          : t('targets.toastBindingDisabled', { key: keyLabel, relay: relay.name })
      );
      await refreshAll();
    } catch (err) {
      toast.error(
        err instanceof Error && err.message ? err.message : t('targets.toastBindingToggleFailed')
      );
    }
  }

  async function handleResetLiveOverride(key: StreamKey, relay: Relay) {
    if (!canManageRelay(relay) || relaysStore.isSettingLiveOverride(key.id, relay.id)) return;
    try {
      await relaysStore.setLiveOverride(key.id, relay.id, null);
      toast.success(t('streams.toastLiveOverrideReset', { name: relay.name }));
      await refreshAll();
    } catch (err) {
      toast.error(
        err instanceof Error && err.message ? err.message : t('streams.toastLiveOverrideFailed')
      );
    }
  }

  async function handleClearPendingOverride(key: StreamKey, relay: Relay, bindingOn: boolean) {
    const busyKey = `${key.id}:${relay.id}`;
    if (!canManageRelay(relay) || pendingClearIds[busyKey]) return;
    pendingClearIds = { ...pendingClearIds, [busyKey]: true };
    try {
      const res = await relaysStore.setBroadcastPlan(key.id, [
        { relay_id: relay.id, enabled: bindingOn, remember_default: false }
      ]);
      perKeyRelays = { ...perKeyRelays, [res.stream_key_id]: res.relays };
      if (res.broadcast_plan) {
        keys = keys.map((k) =>
          k.id === res.stream_key_id ? { ...k, broadcast_plan: res.broadcast_plan } : k
        );
      }
      toast.success(
        t('targets.toastPendingCleared', {
          key: formatKeyLabel(key),
          relay: relay.name
        })
      );
    } catch (err) {
      toast.error(
        err instanceof Error && err.message ? err.message : t('targets.toastPendingClearFailed')
      );
    } finally {
      const next = { ...pendingClearIds };
      delete next[busyKey];
      pendingClearIds = next;
    }
  }

  function handleWizardApplied(res: BroadcastPlanResponse) {
    perKeyRelays = { ...perKeyRelays, [res.stream_key_id]: res.relays };
  }

  async function handleCancelPlanForKey(item: StreamKey) {
    if (relaysStore.isCancellingPlan(item.id)) return;
    const trigger = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    try {
      const res = await relaysStore.cancelBroadcastPlan(item.id);
      perKeyRelays = { ...perKeyRelays, [res.stream_key_id]: res.relays };
      keys = keys.map((k) =>
        k.id === item.id ? { ...k, broadcast_plan: res.broadcast_plan ?? clearedPlanSummary() } : k
      );
      notifyCancelPlanResult(
        res.overrides_cleared,
        res.defaults_restored,
        formatKeyLabel(item)
      );
      // The strip (and its cancel button) is gone now: keep focus inside the
      // key card instead of letting it fall back to <body>.
      await tick();
      if (document.activeElement === trigger || document.activeElement === document.body) {
        document.querySelector<HTMLElement>(`[data-key-card="${item.id}"]`)?.focus();
      }
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t('plan.cancelFailed'));
    }
  }

  async function handleRestartRelay(relay: Relay) {
    if (!canManageRelay(relay)) return;
    try {
      const res = await relaysStore.restart(relay.id);
      if (res.restarted) {
        toast.success(t('targets.toastRestarted', { name: relay.name }));
      } else {
        toast.warning(t('targets.toastRestartSkipped', { name: relay.name }));
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('targets.toastRestartFailed'));
    }
  }

  async function handleSelectCandidate(relay: Relay, keyId: number | null) {
    if (!canManageRelay(relay) || relaysStore.isSettingCandidate(relay.id)) return;
    const current = relay.preferred_stream_key_id ?? null;
    if (current === keyId) return;
    try {
      const updated = await relaysStore.setCandidate(relay.id, keyId);
      relaysRequestSeq += 1;
      relays = relays.map((r) => (r.id === updated.id ? { ...r, ...updated } : r));
      if (keyId === null) {
        toast.success(t('targets.toastCandidateCleared'));
      } else {
        const k = keyById.get(keyId);
        const keyLabel = k ? formatKeyLabel(k) : t('targets.candidateUnknownKey', { id: keyId });
        toast.success(t('targets.toastCandidateSet', { key: keyLabel }));
      }
      await refreshAll();
    } catch (err) {
      toast.error(
        err instanceof Error && err.message ? err.message : t('targets.toastCandidateFailed')
      );
    }
  }

  async function confirmDeleteRelay() {
    if (!deleteRelayTarget) return;
    const target = deleteRelayTarget;
    deletingRelay = true;
    try {
      await api.deleteRelay(target.id);
      relaysRequestSeq += 1;
      hideSecret(target.id);
      relays = relays.filter((r) => r.id !== target.id);
      toast.success(t('targets.toastRelayDeleted', { name: target.name }));
      deleteRelayTarget = null;
      await refreshAll();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('targets.toastDeleteRelayFailed'));
    } finally {
      deletingRelay = false;
    }
  }

  // Select Stream Keys modal actions
  async function openBindingModal(relay: Relay) {
    const seq = ++bindingRequestSeq;
    bindingTargetRelay = relay;
    bindingSelectedKeyIds = [];
    bindingError = null;
    bindingConfirmRemoveLive = false;
    bindingLoading = true;
    try {
      // The PUT replaces the whole selection, so never populate the modal from
      // a stale list: refresh targets and keys first (e.g. another session may
      // have created keys or bound them to this target).
      const [freshRelays, freshKeys] = await Promise.all([loadRelays(), loadKeys()]);
      if (seq !== bindingRequestSeq || !bindingTargetRelay || bindingTargetRelay.id !== relay.id) {
        return;
      }
      if (!freshRelays || !freshKeys) {
        bindingTargetRelay = null;
        toast.error(t('targets.errLoadFreshBinding'));
        return;
      }
      await loadPerKeyRelays(freshKeys, freshRelays);
      const freshRelay = freshRelays.find((r) => r.id === relay.id);
      if (!freshRelay) {
        bindingTargetRelay = null;
        toast.error(t('targets.errBindingTargetGone', { name: relay.name }));
        await refreshAll();
        return;
      }
      bindingTargetRelay = freshRelay;
      const boundSet = new Set(boundKeyIds(freshRelay));
      bindingSelectedKeyIds = bindingCandidatesFor(freshRelay, freshKeys)
        .filter((k) => boundSet.has(k.id))
        .map((k) => k.id);
    } finally {
      if (seq === bindingRequestSeq) {
        bindingLoading = false;
      }
    }
  }

  function closeBindingModal() {
    if (bindingSubmitting || bindingConfirmRemoveLive) return;
    bindingRequestSeq += 1;
    bindingLoading = false;
    bindingTargetRelay = null;
    bindingSelectedKeyIds = [];
    bindingError = null;
  }

  function toggleBindingKey(keyId: number) {
    bindingError = null;
    if (bindingSelectedKeyIds.includes(keyId)) {
      bindingSelectedKeyIds = bindingSelectedKeyIds.filter((id) => id !== keyId);
    } else {
      bindingSelectedKeyIds = [...bindingSelectedKeyIds, keyId];
    }
  }

  function requestSubmitBindings(event: SubmitEvent) {
    event.preventDefault();
    if (!bindingTargetRelay || bindingSubmitting || bindingLoading) return;
    bindingError = null;
    if (bindingRemovedLiveKeys.length > 0) {
      bindingConfirmRemoveLive = true;
      return;
    }
    executeSubmitBindings();
  }

  async function executeSubmitBindings() {
    if (!bindingTargetRelay || bindingSubmitting || bindingLoading) return;
    const target = bindingTargetRelay;
    const canManage = canManageRelay(target);
    const submittedIds = [...new Set(bindingSelectedKeyIds)]
      .filter((id) => bindingCandidateKeyIds.has(id))
      .sort((a, b) => a - b);

    bindingSubmitting = true;
    bindingError = null;
    try {
      const res = await api.setRelayStreamKeys(target.id, submittedIds);
      relaysRequestSeq += 1;
      const updated = res.relay;
      if (!canManage && submittedIds.length === 0) {
        hideSecret(target.id);
        relays = relays.filter((r) => r.id !== target.id);
      } else {
        const exists = relays.some((r) => r.id === updated.id);
        relays = exists
          ? relays.map((r) => (r.id === updated.id ? { ...r, ...updated } : r))
          : [...relays, updated].sort((a, b) => a.id - b.id);
        streamsStore.updateRelay(updated);
      }
      bindingConfirmRemoveLive = false;
      bindingRequestSeq += 1;
      bindingLoading = false;
      bindingTargetRelay = null;
      bindingSelectedKeyIds = [];

      const remainingBound = boundKeyIds(updated).length;
      if (submittedIds.length === 0) {
        toast.success(
          canManage
            ? remainingBound === 0
              ? t('targets.toastBindingCleared', { name: target.name })
              : tPlural(
                  remainingBound,
                  'targets.toastBindingClearedForeignRemain_one',
                  'targets.toastBindingClearedForeignRemain_other',
                  { name: target.name }
                )
            : t('targets.toastBindingRemovedMine', { name: target.name })
        );
      } else {
        toast.success(
          tPlural(
            submittedIds.length,
            'targets.toastBindingUpdated_one',
            'targets.toastBindingUpdated_other',
            { name: target.name }
          )
        );
      }
      await refreshAll();
    } catch (err) {
      bindingConfirmRemoveLive = false;
      const msg = err instanceof Error ? err.message : t('targets.errUpdateBinding');
      bindingError = msg;
      toast.error(msg);
    } finally {
      bindingSubmitting = false;
    }
  }

  // One-time secret modal actions
  function openSecretModal(relay: Relay) {
    if (!canManageRelay(relay)) return;
    secretModalRelay = relay;
    secretModalValue = '';
    secretModalShow = false;
    secretModalError = null;
  }

  function closeSecretModal() {
    if (secretModalSubmitting) return;
    secretModalRelay = null;
    secretModalValue = '';
    secretModalShow = false;
    secretModalError = null;
  }

  async function submitSecretForm(event: SubmitEvent) {
    event.preventDefault();
    if (!secretModalRelay) return;
    secretModalError = null;

    const trimmed = secretModalValue.trim();
    if (!trimmed) {
      secretModalError = t('targets.errSecretModalRequired');
      return;
    }

    const target = secretModalRelay;
    secretModalSubmitting = true;
    try {
      const res = await api.updateRelay(target.id, { stream_secret: trimmed });
      relaysRequestSeq += 1;
      relays = relays.map((r) => (r.id === res.relay.id ? { ...r, ...res.relay } : r));
      streamsStore.updateRelay(res.relay);
      hideSecret(target.id);
      const hasLive = liveBoundKeyIds(res.relay).length > 0;
      toast.success(
        res.relay.is_enabled && hasLive
          ? t('targets.toastSecretSetLive', { name: target.name })
          : t('targets.toastSecretSet', { name: target.name })
      );
      secretModalRelay = null;
      secretModalValue = '';
      secretModalShow = false;
      await refreshAll();
    } catch (err) {
      secretModalError = err instanceof Error ? err.message : t('targets.errSetSecret');
    } finally {
      secretModalSubmitting = false;
    }
  }

  // Stream key actions
  function openCreateKeyModal() {
    editingKey = null;
    keyAppName = 'live';
    keyTitle = '';
    keyCustomSecret = '';
    keyEnabled = true;
    keyRecordEnabled = true;
    keyOwnerId = authStore.user ? String(authStore.user.id) : '';
    keyFormError = null;
    keyModalOpen = true;
  }

  function openEditKeyModal(item: StreamKey) {
    editingKey = item;
    keyAppName = item.app_name;
    keyTitle = item.title;
    keyCustomSecret = item.stream_key;
    keyEnabled = item.is_enabled;
    keyRecordEnabled = item.record_enabled;
    keyOwnerId = String(item.user_id);
    keyFormError = null;
    keyModalOpen = true;
  }

  function handleRegenerateKey() {
    const current = keyCustomSecret.trim();
    let next = generateStreamKey();
    while (next === current) {
      next = generateStreamKey();
    }
    keyCustomSecret = next;
    keyFormError = null;
  }

  async function submitKeyForm(event: SubmitEvent) {
    event.preventDefault();
    keyFormError = null;

    const appErr = validateAppName(keyAppName);
    if (appErr) {
      keyFormError = appErr;
      return;
    }

    keySubmitting = true;
    try {
      if (editingKey) {
        const res = await api.updateStreamKey(editingKey.id, {
          app_name: keyAppName.trim(),
          title: keyTitle.trim(),
          stream_key: keyCustomSecret.trim() || undefined,
          is_enabled: keyEnabled,
          record_enabled: keyRecordEnabled
        });
        keysRequestSeq += 1;
        hideKeySecret(editingKey.id);
        keys = keys.map((k) => (k.id === res.stream_key.id ? res.stream_key : k));
        toast.success(t('targets.toastKeyUpdated'));
      } else {
        const payload: {
          app_name?: string;
          title?: string;
          stream_key?: string;
          is_enabled?: boolean;
          record_enabled?: boolean;
          user_id?: number;
        } = {
          app_name: keyAppName.trim(),
          title: keyTitle.trim(),
          is_enabled: keyEnabled,
          record_enabled: keyRecordEnabled
        };
        if (keyCustomSecret.trim()) {
          payload.stream_key = keyCustomSecret.trim();
        }
        if (authStore.isAdmin && keyOwnerId) {
          const parsed = Number(keyOwnerId);
          if (Number.isInteger(parsed) && parsed > 0) {
            payload.user_id = parsed;
          }
        }
        const res = await api.createStreamKey(payload);
        keysRequestSeq += 1;
        keys = [res.stream_key, ...keys];
        toast.success(t('targets.toastKeyCreated'));
      }
      keyModalOpen = false;
      await refreshAll();
    } catch (err) {
      keyFormError = err instanceof Error ? err.message : t('targets.errSaveKey');
    } finally {
      keySubmitting = false;
    }
  }

  function requestToggleKey(item: StreamKey, nextEnabled: boolean) {
    if (!nextEnabled && isKeyLive(item)) {
      disableKeyTarget = item;
      return;
    }
    executeToggleKey(item, nextEnabled);
  }

  async function executeToggleKey(item: StreamKey, nextEnabled: boolean) {
    keyTogglePendingIds = { ...keyTogglePendingIds, [item.id]: true };
    try {
      const res = await api.updateStreamKey(item.id, { is_enabled: nextEnabled });
      keysRequestSeq += 1;
      keys = keys.map((k) => (k.id === res.stream_key.id ? res.stream_key : k));
      toast.success(
        nextEnabled
          ? t('targets.toastKeyEnabled', { name: formatKeyLabel(item) })
          : t('targets.toastKeyDisabled', { name: formatKeyLabel(item) })
      );
      await refreshAll();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('targets.errToggleKey'));
    } finally {
      const next = { ...keyTogglePendingIds };
      delete next[item.id];
      keyTogglePendingIds = next;
      disableKeyTarget = null;
    }
  }

  async function confirmDeleteKey() {
    if (!deleteKeyTarget) return;
    const target = deleteKeyTarget;
    deletingKey = true;
    try {
      await api.deleteStreamKey(target.id);
      keysRequestSeq += 1;
      relaysRequestSeq += 1;
      hideKeySecret(target.id);
      keys = keys.filter((k) => k.id !== target.id);
      relays = relays.map((r) => ({
        ...r,
        bound_stream_key_ids: boundKeyIds(r).filter((id) => id !== target.id),
        bindings: r.bindings?.filter((b) => b.stream_key_id !== target.id),
        preferred_stream_key_id:
          r.preferred_stream_key_id === target.id ? null : r.preferred_stream_key_id,
        active_stream_key_id:
          r.active_stream_key_id === target.id ? null : r.active_stream_key_id
      }));
      toast.success(t('targets.toastKeyDeleted', { name: formatKeyLabel(target) }));
      const nextPerKey = { ...perKeyRelays };
      delete nextPerKey[target.id];
      perKeyRelays = nextPerKey;
      deleteKeyTarget = null;
      await refreshAll();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('targets.errDeleteKey'));
    } finally {
      deletingKey = false;
    }
  }
</script>

<div class="space-y-8">
  <!-- Header -->
  <div class="flex flex-col gap-4 sm:flex-row sm:items-end sm:justify-between">
    <div class="min-w-0">
      <h1 class="text-2xl font-semibold tracking-tight text-zinc-50">{t('targets.title')}</h1>
      <p class="mt-1.5 max-w-2xl text-sm leading-relaxed text-zinc-400">
        {t('targets.subtitle')}
      </p>
    </div>

    <div class="flex flex-wrap items-center gap-2 max-sm:w-full">
      <button
        type="button"
        onclick={() => {
          wizardKeyId = null;
          wizardOpen = true;
        }}
        class="inline-flex min-h-[42px] shrink-0 cursor-pointer items-center justify-center gap-2 rounded-xl border border-white/12 bg-zinc-900 px-4 text-sm font-medium whitespace-nowrap text-zinc-100 transition-colors hover:border-white/22 hover:bg-zinc-800 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:flex-1"
      >
        <Icon name="clipboard-list" size={16} />
        <span>{t('wizard.openButton')}</span>
      </button>
      <button
        type="button"
        onclick={openCreateRelayModal}
        class="inline-flex min-h-[42px] shrink-0 cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold whitespace-nowrap text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 max-sm:flex-1"
      >
        <Icon name="plus" size={17} />
        <span>{t('targets.addRelay')}</span>
      </button>
    </div>
  </div>

  <!-- Section 1: Relay Targets (primary, full width) -->
  <section aria-label={t('targets.relaysSectionAria')} class="space-y-4">
    <div class="space-y-1.5">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <h2 class="text-base font-semibold tracking-tight text-zinc-100">
          {t('targets.relaysHeading')}
          <span class="font-mono-num ml-1 text-sm font-normal text-zinc-400">({displayRelays.length})</span>
        </h2>
        <button
          type="button"
          onclick={refreshAll}
          disabled={relaysLoading && keysLoading}
          class="inline-flex min-h-[34px] cursor-pointer items-center gap-1.5 rounded-lg px-2.5 text-xs font-medium text-zinc-400 transition-colors hover:bg-white/6 hover:text-zinc-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50 max-sm:min-h-[38px]"
        >
          <Icon name={relaysLoading ? 'spinner' : 'refresh'} size={13} />
          <span>{t('common.update')}</span>
        </button>
      </div>
      <p class="flex items-start gap-1.5 text-xs leading-relaxed text-zinc-400">
        <Icon name="info" size={13} class="mt-0.5 shrink-0 text-zinc-500" />
        <span>{t('targets.defaultSwitchHint')}</span>
      </p>
    </div>

    {#if relaysError}
      <div
        role="alert"
        class="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-rose-500/30 bg-rose-500/10 px-5 py-4 text-sm text-rose-200"
      >
        <div class="flex min-w-0 items-center gap-2.5">
          <Icon name="alert" size={18} class="shrink-0 text-rose-400" />
          <span class="break-words">{relaysError}</span>
        </div>
        <button
          type="button"
          onclick={refreshAll}
          class="inline-flex min-h-[36px] shrink-0 cursor-pointer items-center gap-1.5 rounded-xl border border-rose-400/30 bg-rose-500/15 px-3 text-xs font-medium text-rose-100 transition-colors hover:bg-rose-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400"
        >
          <Icon name="refresh" size={14} />
          <span>{t('common.retry')}</span>
        </button>
      </div>
    {/if}

    {#if relaysLoading && relays.length === 0}
      <div class="grid grid-cols-1 gap-4 xl:grid-cols-2">
        {#each [1, 2] as n (n)}
          <div class="h-56 animate-pulse rounded-2xl border border-white/6 bg-zinc-900/80"></div>
        {/each}
      </div>
    {:else if !relaysError && displayRelays.length === 0}
      <div
        class="flex flex-col items-center justify-center rounded-2xl border border-dashed border-white/12 bg-zinc-950/45 px-6 py-12 text-center sm:py-14"
      >
        <div
          class="mb-4 flex h-13 w-13 items-center justify-center rounded-2xl border border-white/10 bg-zinc-900 text-zinc-400"
        >
          <Icon name="share" size={24} />
        </div>
        <h3 class="text-base font-semibold text-zinc-100">{t('targets.emptyTitle')}</h3>
        <p class="mt-2 max-w-md text-sm leading-relaxed text-zinc-400">
          {t('targets.emptyDesc')}
        </p>
        <button
          type="button"
          onclick={openCreateRelayModal}
          class="mt-6 inline-flex min-h-[42px] cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 max-sm:w-full"
        >
          <Icon name="plus" size={16} />
          <span>{t('targets.addRelay')}</span>
        </button>
        {#if !keysLoading && !keysError && keys.length === 0}
          <div class="mt-5 flex flex-wrap items-center justify-center gap-2.5 text-xs text-zinc-400">
            <span>{t('targets.noKeysHint')}</span>
            <button
              type="button"
              onclick={openCreateKeyModal}
              class="inline-flex min-h-[34px] cursor-pointer items-center gap-1.5 rounded-lg border border-white/12 bg-zinc-900 px-3 text-xs font-medium text-zinc-200 transition-colors hover:border-white/22 hover:bg-zinc-800 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
            >
              <Icon name="key" size={13} />
              <span>{t('targets.createKeyFirst')}</span>
            </button>
          </div>
        {/if}
      </div>
    {:else if displayRelays.length > 0}
      <div class="grid grid-cols-1 gap-4 xl:grid-cols-2">
        {#each displayRelays as relay (relay.id)}
          {const canManage = $derived(canManageRelay(relay))}
          {const fullSecret = $derived(
            canManage && relay.stream_secret !== '' ? revealedSecrets[relay.id] : undefined
          )}
          {const secretLoading = $derived(Boolean(secretLoadingIds[relay.id]))}
          {const toggling = $derived(relaysStore.isToggling(relay.id))}
          {const restarting = $derived(relaysStore.isRestarting(relay.id))}
          {const settingCandidate = $derived(relaysStore.isSettingCandidate(relay.id))}
          {const relayOwnerName = $derived(userById.get(relay.user_id)?.username)}
          {const boundIds = $derived(boundKeyIds(relay))}
          {const visibleKeys = $derived(visibleBoundKeys(relay))}
          {const hiddenCount = $derived(hiddenBoundKeyCount(relay))}
          {const preferredId = $derived(relay.preferred_stream_key_id ?? null)}
          {const unknownPreferredId = $derived(
            preferredId !== null && !visibleKeys.some((k) => k.id === preferredId)
              ? preferredId
              : null
          )}
          {const preferredLabel = $derived.by(() => {
            if (preferredId === null) return t('targets.candidateAuto');
            const k =
              visibleKeys.find((item) => item.id === preferredId) ?? keyById.get(preferredId);
            if (k) return formatKeyLabel(k);
            return t('targets.candidateUnknownKey', { id: preferredId });
          })}
          {const hasVisibleLive = $derived(visibleKeys.some((k) => isKeyLive(k)))}
          {const showTelemetry = $derived(
            hasVisibleLive ||
              relay.state === 'connected' ||
              relay.state === 'connecting' ||
              relay.state === 'reconnecting' ||
              relay.state === 'error'
          )}
          {const isOneTimeMissingSecret = $derived(relay.is_one_time && relay.stream_secret === '')}
          {const needsOneTimeSecret = $derived(
            relay.is_one_time && (relay.stream_secret === '' || relay.state === 'awaiting_secret')
          )}
          {const errorHint = $derived(relayErrorHint(relay.last_error))}
          {const errorClass = $derived(relay.last_error_class ?? '')}
          {const errorClassBadge = $derived(getRelayErrorClassBadge(relay))}
          {const isStoppedError = $derived(relay.state === 'error')}
          {const isReconnecting = $derived(relay.state === 'reconnecting')}
          {const showPermanentHint = $derived(isStoppedError && errorClass === 'permanent')}
          {const showOneTimeFallbackHint = $derived(
            isStoppedError && relay.is_one_time && !showPermanentHint && !errorHint
          )}

          <Card padding="p-5" class="flex min-w-0 flex-col gap-4">
            <!-- Top Row -->
            <div class="flex items-start justify-between gap-3">
              <div class="min-w-0 flex-1 space-y-1.5">
                <div class="flex flex-wrap items-center gap-2">
                  <PlatformBadge platform={relay.platform} />
                  <h3 class="truncate text-base font-semibold tracking-tight text-zinc-50">
                    {relay.name}
                  </h3>
                  {#if relay.is_one_time}
                    <span
                      class="inline-flex shrink-0 items-center rounded-md border border-sky-500/30 bg-sky-500/10 px-1.5 py-0.5 text-[10px] font-medium whitespace-nowrap text-sky-300"
                    >
                      {t('targets.oneTimeBadge')}
                    </span>
                  {/if}
                  <StatusBadge state={relay.state} />
                  {#if isReconnecting && errorClassBadge}
                    <span
                      class="inline-flex shrink-0 items-center rounded-full border border-amber-500/25 bg-amber-500/10 px-2 py-0.5 text-[10px] font-medium whitespace-nowrap text-amber-300/90"
                    >
                      {errorClassBadge.label}
                    </span>
                  {/if}
                </div>

                {#if !canManage}
                  <p class="flex items-center gap-1.5 text-xs text-amber-300/90">
                    <Icon name="lock" size={12} class="shrink-0" />
                    <span>
                      {#if relayOwnerName}
                        {t('targets.readOnlyByUser', { username: relayOwnerName })}
                      {:else}
                        {t('targets.readOnlyByOther')}
                      {/if}
                    </span>
                  </p>
                {/if}

                <div class="font-mono-num break-all text-xs text-zinc-400">
                  {relay.rtmp_url}
                </div>
              </div>

              <div
                class="flex shrink-0 items-center gap-1.5 pt-0.5"
                title={t('targets.globalToggleTooltip')}
              >
                <span class="text-[11px] font-medium whitespace-nowrap text-zinc-400">
                  {t('targets.globalSwitchLabel')}
                </span>
                {#if canManage}
                  <Toggle
                    size="sm"
                    checked={relay.is_enabled}
                    loading={toggling}
                    label={t('targets.toggleRelayAria', { name: relay.name })}
                    onchange={(next) => handleToggleRelay(relay, next)}
                  />
                {:else}
                  <span
                    class={`inline-flex shrink-0 items-center rounded-md border px-2 py-0.5 text-[11px] font-medium whitespace-nowrap ${
                      relay.is_enabled
                        ? 'border-emerald-500/25 bg-emerald-500/10 text-emerald-300'
                        : 'border-white/10 bg-zinc-800/80 text-zinc-400'
                    }`}
                  >
                    {relay.is_enabled ? t('common.enabled') : t('common.disabled')}
                  </span>
                {/if}
              </div>
            </div>

            <!-- Global Master Switch Off Banner -->
            {#if !relay.is_enabled}
              <div
                role="status"
                class="flex items-start gap-2 rounded-xl border border-white/12 bg-zinc-900/90 px-3.5 py-2.5 text-xs leading-relaxed text-zinc-300"
              >
                <Icon name="alert" size={14} class="mt-0.5 shrink-0 text-zinc-400" />
                <span>{t('targets.globalDisabledBanner')}</span>
              </div>
            {/if}

            <!-- Awaiting One-Time Secret Banner -->
            {#if relay.state === 'awaiting_secret'}
              <div
                class="flex flex-col gap-2.5 rounded-xl border border-sky-500/25 bg-sky-500/10 px-3.5 py-2.5 text-xs leading-relaxed text-sky-200 sm:flex-row sm:items-center sm:justify-between"
              >
                <div class="flex min-w-0 items-start gap-2">
                  <Icon name="info" size={14} class="mt-0.5 shrink-0 text-sky-400" />
                  <span class="min-w-0">
                    {#if canManage}
                      {t('targets.awaitingOwnerDesc')}
                    {:else}
                      {t('targets.awaitingOtherDesc')}
                    {/if}
                  </span>
                </div>
                {#if canManage}
                  <button
                    type="button"
                    onclick={() => openSecretModal(relay)}
                    class="inline-flex min-h-[34px] shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-lg border border-sky-400/35 bg-sky-500/20 px-3 text-xs font-medium whitespace-nowrap text-sky-100 transition-colors hover:bg-sky-500/30 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-sky-400 max-sm:min-h-[40px] max-sm:w-full"
                  >
                    <Icon name="key" size={13} />
                    <span>{t('targets.setOneTimeSecret')}</span>
                  </button>
                {/if}
              </div>
            {/if}

            <!-- Secret Row -->
            <div class="space-y-1.5">
              <div class="flex flex-col gap-2 rounded-xl border border-white/8 bg-zinc-950/65 px-3 py-2.5 sm:flex-row sm:items-center">
                <div class="flex min-w-0 flex-1 items-baseline gap-2 sm:items-center">
                  <span class="shrink-0 text-[11px] font-medium text-zinc-400">{t('targets.secretLabel')}</span>
                  {#if isOneTimeMissingSecret && fullSecret === undefined}
                    <span class="min-w-0 flex-1 text-xs text-sky-300/90">
                      {t('targets.oneTimeSecretUnset')}
                    </span>
                  {:else}
                    <span class="font-mono-num min-w-0 flex-1 break-all text-xs text-zinc-200">
                      {fullSecret !== undefined ? fullSecret : relay.stream_secret || t('common.notSetYet')}
                    </span>
                  {/if}
                </div>

                {#if canManage && (relay.stream_secret !== '' || fullSecret !== undefined || (relay.is_one_time && relay.state !== 'awaiting_secret'))}
                  <div class="flex shrink-0 flex-wrap items-center justify-end gap-1.5">
                    {#if !isOneTimeMissingSecret && relay.stream_secret !== ''}
                      <button
                        type="button"
                        disabled={secretLoading}
                        onclick={() => toggleRevealSecret(relay)}
                        class="inline-flex min-h-[30px] cursor-pointer items-center gap-1 rounded-lg border border-white/10 bg-zinc-800/80 px-2.5 text-[11px] font-medium text-zinc-200 transition-colors hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50 max-sm:min-h-[36px]"
                      >
                        <Icon
                          name={secretLoading ? 'spinner' : fullSecret !== undefined ? 'eye-off' : 'eye'}
                          size={12}
                        />
                        <span>{fullSecret !== undefined ? t('common.hide') : t('common.show')}</span>
                      </button>
                    {/if}

                    {#if fullSecret !== undefined}
                      <CopyButton
                        value={fullSecret}
                        label={t('targets.copySecret')}
                        compact
                        variant="subtle"
                        class="h-[30px]! min-h-[30px]! w-[30px]! min-w-[30px]! p-0! max-sm:h-9! max-sm:w-9!"
                      />
                    {/if}

                    {#if relay.is_one_time && relay.state !== 'awaiting_secret'}
                      <button
                        type="button"
                        onclick={() => openSecretModal(relay)}
                        class="inline-flex min-h-[30px] cursor-pointer items-center gap-1 rounded-lg border border-sky-400/30 bg-sky-500/12 px-2.5 text-[11px] font-medium text-sky-200 transition-colors hover:bg-sky-500/20 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-sky-400/70 max-sm:min-h-[36px]"
                      >
                        <Icon name="key" size={12} />
                        <span>{needsOneTimeSecret ? t('targets.setOneTimeSecret') : t('targets.changeSecret')}</span>
                      </button>
                    {/if}
                  </div>
                {/if}
              </div>

              {#if fullSecret !== undefined}
                <p class="px-1 text-[11px] text-amber-300/90">
                  {t('targets.secretRevealWarning')}
                </p>
              {/if}
            </div>

            <!-- Applied Stream Keys Section -->
            <div class="space-y-2.5 rounded-xl border border-white/8 bg-zinc-950/40 px-3.5 py-3">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <span class="text-xs font-medium text-zinc-300">{t('targets.appliedKeysLabel')}</span>
                <button
                  type="button"
                  onclick={() => openBindingModal(relay)}
                  class="inline-flex min-h-[32px] cursor-pointer items-center gap-1.5 rounded-lg border border-white/12 bg-zinc-900 px-2.5 text-xs font-medium whitespace-nowrap text-zinc-200 transition-colors hover:border-white/22 hover:bg-zinc-800 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:min-h-[38px]"
                >
                  <Icon name="link" size={13} />
                  <span>{t('targets.chooseKeys')}</span>
                </button>
              </div>

              {#if boundIds.length === 0}
                <div class="text-xs text-zinc-400">
                  <span>{t('targets.noKeysApplied')}</span>
                  <span class="text-zinc-500"> · {t('targets.noKeysAppliedHint')}</span>
                </div>
              {:else if keysLoading && keys.length === 0}
                <p class="text-xs text-zinc-500">{t('targets.loadingKeys')}</p>
              {:else}
                <div class="space-y-2">
                  {#each visibleKeys as k (k.id)}
                    {const binding = $derived(
                      (relay.bindings ?? []).find((b) => b.stream_key_id === k.id)
                    )}
                    {const kLive = $derived(isKeyLive(k))}
                    {const kReconnecting = $derived(kLive ? reconnectingStreamForKey(k.id) : null)}
                    {const kPerKey = $derived(getPerKeyRelay(k.id, relay.id))}
                    {const bindingOn = $derived(
                      typeof kPerKey?.binding_enabled === 'boolean'
                        ? kPerKey.binding_enabled
                        : binding
                          ? binding.is_enabled
                          : true
                    )}
                    {const liveOverride = $derived(kLive ? kPerKey?.live_override : undefined)}
                    {const pendingOverride = $derived(!kLive ? kPerKey?.pending_override : undefined)}
                    {const hasLiveOverride = $derived(typeof liveOverride === 'boolean')}
                    {const hasPendingOverride = $derived(typeof pendingOverride === 'boolean')}
                    {const hasAnyOverride = $derived(hasLiveOverride || hasPendingOverride)}
                    {const effectiveOn = $derived(
                      hasLiveOverride
                        ? liveOverride === true
                        : hasPendingOverride
                          ? pendingOverride === true
                          : bindingOn
                    )}
                    {const kGlobalOff = $derived(!relay.is_enabled)}
                    {const settingBinding = $derived(relaysStore.isSettingBinding(relay.id, k.id))}
                    {const overridingLive = $derived(
                      relaysStore.isSettingLiveOverride(k.id, relay.id)
                    )}
                    {const clearingPending = $derived(isClearingPending(k.id, relay.id))}
                    {const kIsStandby = $derived(
                      kLive &&
                        !kGlobalOff &&
                        effectiveOn &&
                        relay.state !== 'awaiting_secret' &&
                        (kPerKey?.state === 'standby' ||
                          (typeof relay.active_stream_key_id === 'number' &&
                            relay.active_stream_key_id !== k.id))
                    )}
                    {const kLabel = $derived(formatKeyLabel(k))}
                    <div
                      title={kGlobalOff
                        ? t('targets.globalToggleTooltip')
                        : kIsStandby
                          ? standbyTooltipForRelay(relay)
                          : undefined}
                      class={`flex flex-col gap-2 rounded-xl border px-3 py-2.5 text-xs ${
                        kGlobalOff
                          ? 'border-white/8 bg-zinc-900/45 text-zinc-400 opacity-80'
                          : hasAnyOverride
                            ? 'border-amber-500/30 bg-amber-500/5 text-zinc-100'
                            : kIsStandby
                              ? 'border-violet-500/30 bg-violet-500/8 text-violet-100'
                              : kReconnecting
                                ? 'border-amber-500/30 bg-amber-500/8 text-amber-100'
                                : kLive && effectiveOn
                                  ? 'border-emerald-500/25 bg-emerald-500/6 text-zinc-100'
                                  : !bindingOn
                                    ? 'border-white/8 bg-zinc-900/55 text-zinc-400'
                                    : 'border-white/10 bg-zinc-900/85 text-zinc-200'
                      }`}
                    >
                      <div class="flex flex-wrap items-center justify-between gap-2">
                        <div class="min-w-0 flex-1">
                          <div class="flex flex-wrap items-center gap-1.5">
                            <span class="truncate text-xs font-semibold text-zinc-100">
                              {kLabel}
                            </span>

                            {#if kLive}
                              {#if kIsStandby}
                                <span class="inline-flex shrink-0 items-center gap-1 rounded-full border border-violet-500/30 bg-violet-500/12 px-1.5 py-0 text-[10px] font-semibold whitespace-nowrap text-violet-300">
                                  <span class="h-1.5 w-1.5 rounded-full bg-violet-400" aria-hidden="true"></span>
                                  <span>{t('targets.standbyBadge')}</span>
                                </span>
                              {:else if kReconnecting}
                                <span class="tabular-nums inline-flex shrink-0 items-center gap-1 rounded-full border border-amber-500/35 bg-amber-500/12 px-1.5 py-0 text-[10px] font-semibold whitespace-nowrap text-amber-300">
                                  <span class="h-1.5 w-1.5 rounded-full bg-amber-400" aria-hidden="true"></span>
                                  <span>{formatReconnectingBadge(kReconnecting.grace_until)}</span>
                                </span>
                              {:else}
                                <span class="inline-flex shrink-0 items-center gap-1 rounded-full border border-emerald-500/35 bg-emerald-500/12 px-1.5 py-0 text-[10px] font-semibold whitespace-nowrap text-emerald-300">
                                  <span class="h-1.5 w-1.5 rounded-full bg-emerald-400" aria-hidden="true"></span>
                                  <span>{t('common.live')}</span>
                                </span>
                              {/if}
                            {:else}
                              <span class="inline-flex shrink-0 items-center gap-1 rounded-full border border-white/10 bg-zinc-800/80 px-1.5 py-0 text-[10px] font-medium whitespace-nowrap text-zinc-400">
                                <span class="h-1.5 w-1.5 rounded-full bg-zinc-500" aria-hidden="true"></span>
                                <span>{t('targets.keyOfflineBadge')}</span>
                              </span>
                            {/if}
                          </div>

                          <div class="mt-0.5 flex flex-wrap items-center gap-x-1.5 text-[11px] text-zinc-400">
                            <span class="font-mono-num">app: {k.app_name}</span>
                            {#if authStore.isAdmin}
                              <span class="text-zinc-600">·</span>
                              <span>{k.username}</span>
                            {/if}
                          </div>
                        </div>

                        <div class="flex shrink-0 items-center gap-2">
                          {#if canManage}
                            <span
                              class={`text-[11px] font-medium whitespace-nowrap ${
                                bindingOn ? 'text-emerald-300' : 'text-zinc-400'
                              }`}
                            >
                              {bindingOn ? t('targets.defaultOnLabel') : t('targets.defaultOffLabel')}
                            </span>
                            <Toggle
                              size="sm"
                              checked={bindingOn}
                              loading={settingBinding}
                              label={t('targets.bindingToggleAria', {
                                key: kLabel,
                                relay: relay.name,
                                state: bindingOn ? t('common.enabled') : t('common.disabled')
                              })}
                              onchange={(next) => handleToggleBinding(relay, k, next)}
                            />
                          {:else}
                            <span
                              class={`inline-flex shrink-0 items-center rounded-md border px-2 py-0.5 text-[10px] font-medium whitespace-nowrap ${
                                bindingOn
                                  ? 'border-emerald-500/25 bg-emerald-500/10 text-emerald-300'
                                  : 'border-white/10 bg-zinc-800/80 text-zinc-400'
                              }`}
                            >
                              {bindingOn ? t('targets.defaultOnLabel') : t('targets.defaultOffLabel')}
                            </span>
                          {/if}
                        </div>
                      </div>

                      {#if hasLiveOverride}
                        <div class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-amber-500/30 bg-amber-500/10 px-2.5 py-1.5">
                          <span class="text-[11px] font-medium text-amber-200">
                            {liveOverride === true
                              ? t('targets.liveOverrideActiveOn')
                              : t('targets.liveOverrideActiveOff')}
                          </span>
                          {#if canManage}
                            <button
                              type="button"
                              disabled={overridingLive}
                              aria-label={t('targets.resetLiveOverrideAria', {
                                key: kLabel,
                                relay: relay.name
                              })}
                              onclick={() => handleResetLiveOverride(k, relay)}
                              class="inline-flex min-h-[26px] cursor-pointer items-center gap-1 rounded-md border border-amber-400/35 bg-amber-500/15 px-2 text-[11px] font-medium whitespace-nowrap text-amber-100 transition-colors hover:bg-amber-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-amber-400/70 disabled:cursor-not-allowed disabled:opacity-50 max-sm:min-h-[32px]"
                            >
                              {#if overridingLive}
                                <Icon name="spinner" size={11} />
                              {/if}
                              <span>{t('streams.resetToDefault')}</span>
                            </button>
                          {/if}
                        </div>
                      {:else if hasPendingOverride}
                        <div class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-amber-500/30 bg-amber-500/10 px-2.5 py-1.5">
                          <span class="text-[11px] font-medium text-amber-200">
                            {pendingOverride === true
                              ? t('targets.pendingOverrideActiveOn')
                              : t('targets.pendingOverrideActiveOff')}
                          </span>
                          {#if canManage}
                            <button
                              type="button"
                              disabled={clearingPending}
                              aria-label={t('targets.clearPendingAria', {
                                key: kLabel,
                                relay: relay.name
                              })}
                              onclick={() => handleClearPendingOverride(k, relay, bindingOn)}
                              class="inline-flex min-h-[26px] cursor-pointer items-center gap-1 rounded-md border border-amber-400/35 bg-amber-500/15 px-2 text-[11px] font-medium whitespace-nowrap text-amber-100 transition-colors hover:bg-amber-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-amber-400/70 disabled:cursor-not-allowed disabled:opacity-50 max-sm:min-h-[32px]"
                            >
                              {#if clearingPending}
                                <Icon name="spinner" size={11} />
                              {/if}
                              <span>{t('targets.clearPending')}</span>
                            </button>
                          {/if}
                        </div>
                      {/if}
                    </div>
                  {/each}

                  {#if hiddenCount > 0}
                    <span
                      title={t('targets.hiddenKeysTooltip')}
                      class="inline-flex items-center rounded-lg border border-white/10 bg-zinc-800/70 px-2.5 py-1 text-xs text-zinc-300"
                    >
                      <span>{tPlural(hiddenCount, 'targets.hiddenKeysBadge_one', 'targets.hiddenKeysBadge_other')}</span>
                      <span class="sr-only">{t('targets.hiddenKeysSrOnly')}</span>
                    </span>
                  {/if}
                </div>

                {#if boundIds.length > 1}
                  <div class="space-y-2 border-t border-white/6 pt-2.5">
                    <div class="flex flex-wrap items-center gap-2">
                      <span class="inline-flex items-center gap-1.5 text-[11px] font-medium text-zinc-300">
                        <span>{t('targets.candidateLabel')}</span>
                        {#if settingCandidate}
                          <Icon name="spinner" size={12} class="text-emerald-400" />
                        {/if}
                      </span>
                      {#if !canManage}
                        <span class="inline-flex max-w-full items-center gap-1.5 rounded-md border border-white/10 bg-zinc-900/80 px-2 py-0.5 text-[11px] font-medium text-zinc-200">
                          <span class="truncate">{preferredLabel}</span>
                        </span>
                      {/if}
                    </div>

                    {#if canManage}
                      <div
                        role="group"
                        aria-label={t('targets.candidateAria')}
                        aria-busy={settingCandidate}
                        class={`flex flex-wrap gap-1.5 transition-opacity ${settingCandidate ? 'opacity-70' : ''}`}
                      >
                        <button
                          type="button"
                          disabled={settingCandidate}
                          aria-pressed={preferredId === null}
                          onclick={() => handleSelectCandidate(relay, null)}
                          class={`inline-flex min-h-[34px] max-w-full cursor-pointer items-center gap-1.5 rounded-lg border px-2.5 text-xs font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed max-sm:min-h-[38px] ${
                            preferredId === null
                              ? 'border-emerald-500/45 bg-emerald-500/15 text-emerald-100'
                              : 'border-white/10 bg-zinc-900/80 text-zinc-300 hover:border-white/22 hover:bg-zinc-800 hover:text-zinc-100'
                          }`}
                        >
                          <span class="truncate">{t('targets.candidateAuto')}</span>
                        </button>

                        {#each visibleKeys as k (k.id)}
                          {const selected = $derived(preferredId === k.id)}
                          {const kLive = $derived(isKeyLive(k))}
                          <button
                            type="button"
                            disabled={settingCandidate}
                            aria-pressed={selected}
                            onclick={() => handleSelectCandidate(relay, k.id)}
                            class={`inline-flex min-h-[34px] max-w-full cursor-pointer items-center gap-1.5 rounded-lg border px-2.5 text-xs font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed max-sm:min-h-[38px] ${
                              selected
                                ? 'border-emerald-500/45 bg-emerald-500/15 text-emerald-100'
                                : 'border-white/10 bg-zinc-900/80 text-zinc-300 hover:border-white/22 hover:bg-zinc-800 hover:text-zinc-100'
                            }`}
                          >
                            <span
                              class={`h-1.5 w-1.5 shrink-0 rounded-full ${
                                kLive ? 'bg-emerald-400' : 'bg-zinc-500'
                              }`}
                              aria-hidden="true"
                            ></span>
                            <span class="truncate">{formatKeyLabel(k)}</span>
                          </button>
                        {/each}

                        {#if unknownPreferredId !== null}
                          <span
                            title={t('targets.hiddenKeysTooltip')}
                            class="inline-flex min-h-[34px] max-w-full items-center gap-1.5 rounded-lg border border-emerald-500/40 bg-emerald-500/12 px-2.5 text-xs font-medium text-emerald-100 max-sm:min-h-[38px]"
                          >
                            <Icon name="lock" size={11} class="shrink-0 text-emerald-300" />
                            <span class="truncate">
                              {t('targets.candidateUnknownKey', { id: unknownPreferredId })}
                            </span>
                          </span>
                        {/if}
                      </div>
                    {/if}

                    <p class="text-[11px] leading-relaxed text-zinc-400">
                      {t('targets.candidateHint')}
                    </p>
                  </div>
                {/if}
              {/if}
            </div>

            <!-- Live Telemetry -->
            {#if showTelemetry}
              <div class="flex flex-col gap-2.5 rounded-xl border border-white/6 bg-zinc-950/60 px-3 py-2.5 sm:flex-row sm:items-center sm:justify-between">
                <div class="grid min-w-0 flex-1 grid-cols-2 gap-x-4 gap-y-2 text-[11px] sm:grid-cols-4">
                  <div>
                    <div class="text-zinc-400">{t('targets.outBitrate')}</div>
                    <div class="font-mono-num mt-0.5 font-medium text-purple-300">
                      {formatBitrate(relay.bitrate_kbps)}
                    </div>
                  </div>
                  <div>
                    <div class="text-zinc-400">{t('targets.dropped')}</div>
                    <div
                      class={`font-mono-num mt-0.5 font-medium ${
                        relay.dropped_frames > 0 ? 'text-amber-300' : 'text-zinc-200'
                      }`}
                    >
                      {relay.dropped_frames}
                    </div>
                  </div>
                  <div>
                    <div class="text-zinc-400">{t('targets.reconnects')}</div>
                    <div class="font-mono-num mt-0.5 font-medium text-zinc-200">
                      {relay.reconnect_count}
                    </div>
                  </div>
                  <div>
                    <div class="text-zinc-400">{t('targets.bytesSent')}</div>
                    <div class="font-mono-num mt-0.5 font-medium text-zinc-200">
                      {formatBytes(relay.bytes_sent)}
                    </div>
                  </div>
                </div>

                {#if canManage && (hasVisibleLive || relay.state === 'error') && relay.stream_secret !== '' && relay.state !== 'awaiting_secret'}
                  <button
                    type="button"
                    disabled={restarting ||
                      !relay.is_enabled ||
                      relay.state === 'disabled' ||
                      relay.state === 'standby'}
                    title={relay.state === 'standby'
                      ? t('streams.standbyRestartTooltip')
                      : !relay.is_enabled
                        ? t('targets.globalToggleTooltip')
                        : relay.state === 'disabled'
                          ? t('streams.disabledRestartTooltip')
                          : undefined}
                    onclick={() => handleRestartRelay(relay)}
                    class="inline-flex min-h-[34px] shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-lg border border-white/10 bg-zinc-800 px-3 text-xs font-medium whitespace-nowrap text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-45 max-sm:min-h-[40px] max-sm:w-full"
                  >
                    <Icon name={restarting ? 'spinner' : 'refresh'} size={13} />
                    <span>{t('targets.forceReconnect')}</span>
                  </button>
                {/if}
              </div>
            {/if}

            <!-- Last Error -->
            {#if relay.last_error || isStoppedError}
              <div
                title={relay.last_error || t('relay.autoReconnectStopped')}
                class={`flex items-start gap-2 rounded-lg border px-3 py-2 text-xs ${
                  isReconnecting
                    ? 'border-amber-500/25 bg-amber-500/10 text-amber-200'
                    : 'border-rose-500/25 bg-rose-500/10 text-rose-300'
                }`}
              >
                <Icon
                  name="alert"
                  size={14}
                  class={`mt-0.5 shrink-0 ${isReconnecting ? 'text-amber-400' : 'text-rose-400'}`}
                />
                <div class="min-w-0 flex-1 space-y-1">
                  {#if isStoppedError}
                    <div class="flex flex-wrap items-center gap-1.5">
                      <span class="font-semibold text-rose-200">
                        {t('relay.autoReconnectStopped')}
                      </span>
                      {#if errorClassBadge}
                        <span
                          class="inline-flex shrink-0 items-center rounded-md border border-rose-400/35 bg-rose-500/20 px-1.5 py-0.5 text-[10px] font-medium whitespace-nowrap text-rose-100"
                        >
                          {errorClassBadge.label}
                        </span>
                      {/if}
                    </div>
                  {/if}

                  {#if showPermanentHint}
                    <p class="break-words leading-snug text-rose-200/95">
                      {relay.is_one_time
                        ? t('relay.errorHint.permanentOneTime')
                        : t('relay.errorHint.permanent')}
                    </p>
                  {/if}

                  {#if errorHint}
                    <p class="break-words font-medium leading-snug">{errorHint}</p>
                  {:else if showOneTimeFallbackHint}
                    <p class="break-words font-medium leading-snug text-rose-200/95">
                      {t('relay.errorHint.oneTimeError')}
                    </p>
                  {/if}

                  {#if relay.last_error}
                    {#if errorHint || showPermanentHint || isStoppedError}
                      <p
                        class={`break-words font-mono text-[11px] leading-snug ${
                          isReconnecting ? 'text-amber-300/75' : 'text-rose-300/75'
                        }`}
                      >
                        {relay.last_error}
                      </p>
                    {:else}
                      <span class="block break-words">{relay.last_error}</span>
                    {/if}
                  {/if}
                </div>
              </div>
            {/if}

            <!-- Footer Actions (owner/admin only; no unbind button) -->
            {#if canManage}
              <div class="mt-auto flex flex-wrap items-center justify-end gap-1.5 border-t border-white/6 pt-3">
                <button
                  type="button"
                  onclick={() => openEditRelayModal(relay)}
                  class="inline-flex min-h-[34px] cursor-pointer items-center gap-1 rounded-lg px-2.5 text-xs font-medium text-zinc-300 transition-colors hover:bg-white/8 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:min-h-[40px]"
                >
                  <Icon name="edit" size={13} />
                  <span>{t('common.edit')}</span>
                </button>
                <button
                  type="button"
                  onclick={() => (deleteRelayTarget = relay)}
                  class="inline-flex min-h-[34px] cursor-pointer items-center gap-1 rounded-lg px-2.5 text-xs font-medium text-rose-300 transition-colors hover:bg-rose-500/12 hover:text-rose-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400/70 max-sm:min-h-[40px]"
                >
                  <Icon name="trash" size={13} />
                  <span>{t('common.delete')}</span>
                </button>
              </div>
            {/if}
          </Card>
        {/each}
      </div>
    {/if}
  </section>

  <!-- Section 2: Stream Keys (secondary, below relay targets) -->
  <section aria-label={t('targets.keysSectionAria')} class="space-y-4 border-t border-white/8 pt-7">
    <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
      <div class="min-w-0">
        <h2 class="text-base font-semibold tracking-tight text-zinc-100">
          {t('targets.keysHeading')}
          <span class="font-mono-num ml-1 text-sm font-normal text-zinc-400">({keys.length})</span>
        </h2>
        <p class="mt-1 flex items-start gap-1.5 text-xs leading-relaxed text-zinc-400">
          <Icon name="info" size={13} class="mt-0.5 shrink-0 text-sky-400" />
          <span>
            {t('targets.obsRecommendPrefix')}<span class="font-mono-num text-zinc-300">{t('targets.obsRecommendSpec')}</span>{t('targets.obsRecommendSuffix')}
          </span>
        </p>
      </div>

      <div class="flex shrink-0 flex-wrap items-center gap-2">
        <button
          type="button"
          onclick={refreshAll}
          disabled={keysLoading}
          class="inline-flex min-h-[38px] cursor-pointer items-center gap-1.5 rounded-xl px-2.5 text-xs font-medium text-zinc-400 transition-colors hover:bg-white/6 hover:text-zinc-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50 max-sm:min-h-[40px]"
        >
          <Icon name={keysLoading ? 'spinner' : 'refresh'} size={13} />
          <span>{t('common.update')}</span>
        </button>
        <button
          type="button"
          onclick={openCreateKeyModal}
          class="inline-flex min-h-[38px] shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/12 bg-zinc-900 px-3.5 text-xs font-medium whitespace-nowrap text-zinc-200 transition-colors hover:border-white/22 hover:bg-zinc-800 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:min-h-[40px]"
        >
          <Icon name="plus" size={15} />
          <span>{t('targets.addKey')}</span>
        </button>
      </div>
    </div>

    {#if noIngestListener}
      <div
        role="alert"
        class="flex items-start gap-2 rounded-xl border border-amber-500/30 bg-amber-500/10 px-4 py-3 text-xs leading-relaxed text-amber-200"
      >
        <Icon name="alert" size={15} class="mt-0.5 shrink-0 text-amber-400" />
        <span>{t('targets.noIngestListener')}</span>
      </div>
    {:else if serverInfoError}
      <div
        role="alert"
        class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-rose-500/25 bg-rose-500/10 px-4 py-3 text-xs text-rose-200"
      >
        <div class="flex items-center gap-2">
          <Icon name="alert" size={14} class="shrink-0 text-rose-400" />
          <span>{serverInfoError}</span>
        </div>
        <button
          type="button"
          onclick={loadServerInfo}
          class="inline-flex min-h-[30px] cursor-pointer items-center gap-1 rounded-lg border border-rose-400/30 bg-rose-500/15 px-2.5 text-xs font-medium transition-colors hover:bg-rose-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400"
        >
          <Icon name="refresh" size={12} />
          <span>{t('common.retry')}</span>
        </button>
      </div>
    {/if}

    {#if keysError}
      <div
        role="alert"
        class="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-rose-500/30 bg-rose-500/10 px-5 py-4 text-sm text-rose-200"
      >
        <div class="flex min-w-0 items-center gap-2.5">
          <Icon name="alert" size={18} class="shrink-0 text-rose-400" />
          <span class="break-words">{keysError}</span>
        </div>
        <button
          type="button"
          onclick={refreshAll}
          class="inline-flex min-h-[36px] shrink-0 cursor-pointer items-center gap-1.5 rounded-xl border border-rose-400/30 bg-rose-500/15 px-3 text-xs font-medium text-rose-100 transition-colors hover:bg-rose-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400"
        >
          <Icon name="refresh" size={14} />
          <span>{t('common.retry')}</span>
        </button>
      </div>
    {/if}

    {#if keysLoading && keys.length === 0}
      <div class="grid grid-cols-1 gap-4 lg:grid-cols-2">
        {#each [1, 2] as n (n)}
          <div class="h-48 animate-pulse rounded-2xl border border-white/6 bg-zinc-900/80"></div>
        {/each}
      </div>
    {:else if !keysError && keys.length === 0}
      <div
        class="flex flex-col items-center justify-center rounded-2xl border border-dashed border-white/10 bg-zinc-950/35 px-6 py-10 text-center"
      >
        <div
          class="mb-3 flex h-11 w-11 items-center justify-center rounded-2xl border border-white/10 bg-zinc-900 text-zinc-400"
        >
          <Icon name="keys" size={20} />
        </div>
        <h3 class="text-sm font-semibold text-zinc-100">{t('targets.emptyKeysTitle')}</h3>
        <p class="mt-1.5 max-w-md text-xs leading-relaxed text-zinc-400">
          {t('targets.emptyKeysDesc')}
        </p>
        <button
          type="button"
          onclick={openCreateKeyModal}
          class="mt-5 inline-flex min-h-[38px] cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/12 bg-zinc-900 px-4 text-xs font-medium text-zinc-200 transition-colors hover:border-white/22 hover:bg-zinc-800 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:min-h-[40px] max-sm:w-full"
        >
          <Icon name="plus" size={14} />
          <span>{t('targets.addKey')}</span>
        </button>
      </div>
    {:else if keys.length > 0}
      <div class="grid grid-cols-1 gap-4 lg:grid-cols-2">
        {#each keys as item (item.id)}
          {const isLive = $derived(isKeyLive(item))}
          {const reconnectingStream = $derived(isLive ? reconnectingStreamForKey(item.id) : null)}
          {const revealed = $derived(Boolean(revealedKeyIds[item.id]))}
          {const toggling = $derived(Boolean(keyTogglePendingIds[item.id]))}
          {const obsServer = $derived(getPreferredObsServer(item.app_name))}
          {const appliedRelays = $derived(relaysByKeyId.get(item.id) ?? [])}
          {const planSummary = $derived(getPlanSummary(item))}
          {const keyPlanRelays = $derived(
            isLive ? (liveStreamByKeyId.get(item.id)?.relays ?? []) : (perKeyRelays[item.id] ?? [])
          )}
          {const keyOverrideCount = $derived(
            keyPlanRelays.filter(
              (r) => typeof r.live_override === 'boolean' || typeof r.pending_override === 'boolean'
            ).length
          )}
          {const planOverridesCount = $derived(
            Math.max(planSummary.pending_overrides + planSummary.live_overrides, keyOverrideCount)
          )}
          {const planDefaultsCount = $derived(planSummary.revertible_defaults)}
          {const hasPlanSetup = $derived(planOverridesCount > 0 || planDefaultsCount > 0)}
          {const keyRevertible = $derived(revertibleRelays(keyPlanRelays))}
          {const cancellingPlan = $derived(relaysStore.isCancellingPlan(item.id))}

          <Card padding="p-5" class="flex min-w-0 flex-col gap-3.5">
            <!-- Header -->
            <div
              tabindex="-1"
              data-key-card={item.id}
              class="flex items-start justify-between gap-3 focus:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-emerald-400/60"
            >
              <div class="min-w-0 flex-1">
                <div class="flex flex-wrap items-center gap-2">
                  <h3 class="truncate text-sm font-semibold text-zinc-50">
                    {formatKeyLabel(item)}
                  </h3>
                  {#if isLive}
                    {#if reconnectingStream}
                      <span class="tabular-nums inline-flex shrink-0 items-center gap-1 rounded-full border border-amber-500/35 bg-amber-500/12 px-2 py-0.5 text-[10px] font-semibold whitespace-nowrap text-amber-300">
                        <span class="h-1.5 w-1.5 rounded-full bg-amber-400" aria-hidden="true"></span>
                        <span>{formatReconnectingBadge(reconnectingStream.grace_until)}</span>
                      </span>
                    {:else}
                      <span class="inline-flex shrink-0 items-center gap-1 rounded-full border border-emerald-500/35 bg-emerald-500/12 px-2 py-0.5 text-[10px] font-semibold whitespace-nowrap text-emerald-300">
                        <span class="h-1.5 w-1.5 rounded-full bg-emerald-400" aria-hidden="true"></span>
                        <span>{t('common.live')}</span>
                      </span>
                    {/if}
                  {/if}
                  {#if item.record_enabled}
                    <span
                      title={serverRecordDisabled
                        ? t('targets.keyDvrServerDisabledTitle')
                        : t('targets.keyDvrTitle')}
                      class={`inline-flex shrink-0 items-center gap-1 rounded-full border px-2 py-0.5 text-[10px] font-semibold whitespace-nowrap ${
                        serverRecordDisabled
                          ? 'border-white/12 bg-zinc-800/70 text-zinc-400'
                          : 'border-rose-500/30 bg-rose-500/10 text-rose-300'
                      }`}
                    >
                      <span
                        class={`h-1.5 w-1.5 rounded-full ${
                          serverRecordDisabled ? 'bg-zinc-500' : 'bg-rose-400'
                        }`}
                        aria-hidden="true"
                      ></span>
                      <span>{t('targets.keyDvrBadge')}</span>
                    </span>
                  {/if}
                </div>
                <div class="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-zinc-400">
                  <span class="font-mono-num text-zinc-300">app: {item.app_name}</span>
                  {#if authStore.isAdmin}
                    <span class="text-zinc-600">·</span>
                    <span>{t('common.owner')} {item.username}</span>
                  {/if}
                </div>
              </div>

              <Toggle
                size="sm"
                checked={item.is_enabled}
                loading={toggling}
                label={t('targets.toggleKeyAria', { name: formatKeyLabel(item) })}
                onchange={(next) => requestToggleKey(item, next)}
              />
            </div>

            <!-- OBS Ingest Server -->
            <div class="flex flex-col gap-2 rounded-xl border border-white/8 bg-zinc-950/65 px-3 py-2.5 sm:flex-row sm:items-center sm:justify-between">
              <div class="min-w-0 flex-1">
                <div class="flex flex-wrap items-center gap-1.5 text-[11px] font-medium text-zinc-400">
                  <span>{t('targets.obsServerLabel')}</span>
                  {#if obsServer}
                    <span
                      class={`inline-flex items-center gap-1 rounded px-1.5 py-0 text-[10px] font-medium ${
                        obsServer.protocol === 'RTMPS'
                          ? 'border border-emerald-500/25 bg-emerald-500/10 text-emerald-300'
                          : 'border border-sky-500/25 bg-sky-500/10 text-sky-300'
                      }`}
                    >
                      {#if obsServer.protocol === 'RTMPS'}
                        <Icon name="lock" size={9} />
                      {/if}
                      <span>{obsServer.protocol}</span>
                    </span>
                  {/if}
                </div>

                {#if obsServer}
                  <div
                    class={`font-mono-num mt-1 break-all text-xs ${
                      obsServer.protocol === 'RTMPS' ? 'text-emerald-300' : 'text-sky-300'
                    }`}
                  >
                    {obsServer.url}
                  </div>
                {:else if serverInfoLoading && !serverInfo}
                  <div class="mt-1 text-xs text-zinc-500">{t('common.loading')}</div>
                {:else if serverInfoError && !serverInfo}
                  <div class="mt-1 text-xs text-rose-300">{t('common.loadFailed')}</div>
                {:else}
                  <div class="mt-1 text-xs text-amber-300">{t('common.notEnabled')}</div>
                {/if}
              </div>

              {#if obsServer}
                <CopyButton
                  value={obsServer.url}
                  variant="subtle"
                  class="shrink-0 max-sm:w-full"
                />
              {/if}
            </div>

            <!-- Stream Key Row -->
            <div class="flex items-center gap-1.5 rounded-xl border border-white/8 bg-zinc-950/65 px-3 py-2">
              <span class="shrink-0 text-[11px] font-medium text-zinc-400">{t('targets.streamKeyLabel')}</span>
              <span class="font-mono-num min-w-0 flex-1 break-all text-xs text-zinc-200">
                {revealed ? item.stream_key : maskSecret(item.stream_key)}
              </span>
              <button
                type="button"
                onclick={() => toggleRevealKeySecret(item.id)}
                aria-label={revealed ? t('targets.hideKeyAria') : t('targets.showKeyAria')}
                aria-pressed={revealed}
                title={revealed ? t('targets.hideKeyTitle') : t('targets.showKeyTitle')}
                class="inline-flex h-7 w-7 shrink-0 cursor-pointer items-center justify-center rounded-lg text-zinc-400 transition-colors hover:bg-white/8 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:h-9 max-sm:w-9"
              >
                <Icon name={revealed ? 'eye-off' : 'eye'} size={14} />
              </button>
              <CopyButton
                value={item.stream_key}
                label={t('targets.copyKey')}
                compact
                class="h-7! min-h-[28px]! w-7! min-w-[28px]! p-0! max-sm:h-9! max-sm:w-9!"
              />
            </div>

            {#if revealed}
              <p class="-mt-1.5 px-1 text-[11px] text-amber-300/90">
                {t('targets.keyRevealWarning')}
              </p>
            {/if}

            <!-- Broadcast Setup Summary Strip -->
            {#if hasPlanSetup}
              <div class="flex flex-col gap-2.5 rounded-xl border border-amber-500/30 bg-amber-500/8 px-3 py-2.5 sm:flex-row sm:items-center sm:justify-between">
                <div class="min-w-0 flex-1 space-y-1.5">
                  <div class="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5 text-xs text-amber-100">
                    <span class="font-medium text-amber-200">{t('plan.summaryLabel')}</span>
                    <span class="text-amber-300/60" aria-hidden="true">·</span>
                    <span class="text-amber-100/90">
                      {formatSetupSummaryCounts(planOverridesCount, planDefaultsCount)}
                    </span>
                  </div>
                  {#if keyRevertible.length > 0}
                    <div class="flex flex-wrap gap-1.5">
                      {#each keyRevertible as r (r.id)}
                        <span class="inline-flex max-w-full items-center gap-1.5 rounded-lg border border-amber-500/25 bg-amber-500/6 px-2 py-0.5 text-[11px] text-amber-200/90">
                          <PlatformIcon platform={r.platform} size={12} colored />
                          <span class="truncate">{r.name}</span>
                          <span class="text-amber-300/60" aria-hidden="true">·</span>
                          <span class="shrink-0 font-medium whitespace-nowrap text-amber-200">
                            {t('plan.restoreDefaultBadge', {
                              state: r.restore_default_to
                                ? t('wizard.stateOn')
                                : t('wizard.stateOff')
                            })}
                          </span>
                        </span>
                      {/each}
                    </div>
                  {/if}
                </div>
                <div class="flex shrink-0 flex-wrap items-center gap-2 max-sm:w-full">
                  {#if item.is_enabled}
                    <button
                      type="button"
                      disabled={cancellingPlan}
                      aria-label={t('plan.editForKeyAria', { key: formatKeyLabel(item) })}
                      onclick={() => {
                        wizardKeyId = item.id;
                        focusKeyAfterWizardRefresh = item.id;
                        wizardOpen = true;
                      }}
                      class="inline-flex min-h-[40px] shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/12 bg-zinc-900 px-3 text-xs font-medium whitespace-nowrap text-zinc-100 transition-colors hover:border-white/22 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-55 max-sm:flex-1"
                    >
                      <Icon name="edit" size={14} />
                      <span>{t('plan.editButton')}</span>
                    </button>
                  {/if}
                  <CancelPlanButton
                    busy={cancellingPlan}
                    disabled={cancellingPlan}
                    ariaLabel={t('plan.cancelForKeyAria', { key: formatKeyLabel(item) })}
                    onclick={() => handleCancelPlanForKey(item)}
                  />
                </div>
              </div>
            {/if}

            <!-- Applied Relay Targets (read-only chips) -->
            <div class="space-y-1.5">
              <div class="text-[11px] font-medium text-zinc-400">{t('targets.appliedRelaysLabel')}</div>
              {#if appliedRelays.length === 0}
                <p class="text-xs text-zinc-500">{t('targets.noRelaysApplied')}</p>
              {:else}
                <div class="flex flex-wrap gap-1.5">
                  {#each appliedRelays as r (r.id)}
                    {const keyRelayState = $derived(relayStateForKey(item.id, r, isLive))}
                    {const stateMeta = $derived(getRelayStateMeta(keyRelayState))}
                    {const keyPerKey = $derived(getPerKeyRelay(item.id, r.id))}
                    {const chipGlobalOff = $derived(!r.is_enabled)}
                    {const hasLiveOverride = $derived(
                      !chipGlobalOff && isLive && typeof keyPerKey?.live_override === 'boolean'
                    )}
                    {const hasPendingOverride = $derived(
                      !chipGlobalOff && !isLive && typeof keyPerKey?.pending_override === 'boolean'
                    )}
                    {const chipDisabled = $derived(keyRelayState === 'disabled')}
                    {const chipTitle = $derived(
                      hasLiveOverride
                        ? `${r.name} (${stateMeta.label} · ${
                            keyPerKey?.live_override === true
                              ? t('streams.liveOverrideOnBadge')
                              : t('streams.liveOverrideOffBadge')
                          })`
                        : hasPendingOverride
                          ? keyPerKey?.pending_override === true
                            ? t('targets.chipPendingOnTitle', {
                                name: r.name,
                                state: stateMeta.label
                              })
                            : t('targets.chipPendingOffTitle', {
                                name: r.name,
                                state: stateMeta.label
                              })
                          : `${r.name} (${stateMeta.label})`
                    )}
                    <span
                      title={chipTitle}
                      class={`inline-flex max-w-full items-center gap-1.5 rounded-lg border px-2 py-1 text-xs ${
                        hasLiveOverride || hasPendingOverride
                          ? hasPlanSetup
                            ? 'border-amber-500/25 bg-zinc-900/90 text-zinc-200'
                            : 'border-amber-500/35 bg-amber-500/10 text-amber-100'
                          : chipDisabled
                            ? 'border-white/8 bg-zinc-900/50 text-zinc-400'
                            : 'border-white/10 bg-zinc-900/90 text-zinc-200'
                      }`}
                    >
                      <PlatformIcon
                        platform={r.platform}
                        size={13}
                        colored
                        class={chipDisabled && !hasPendingOverride && !hasLiveOverride ? 'opacity-55' : ''}
                      />
                      <span class="truncate">{r.name}</span>
                      <span
                        class={`h-1.5 w-1.5 shrink-0 rounded-full ${
                          hasLiveOverride || hasPendingOverride ? 'bg-amber-400' : stateMeta.dotClass
                        }`}
                        aria-hidden="true"
                      ></span>
                      {#if hasPendingOverride}
                        <span class="shrink-0 text-[10px] font-medium whitespace-nowrap text-amber-300">
                          {keyPerKey?.pending_override === true
                            ? t('streams.pendingOverrideOnBadge')
                            : t('streams.pendingOverrideOffBadge')}
                        </span>
                      {:else if hasLiveOverride}
                        <span class="shrink-0 text-[10px] font-medium whitespace-nowrap text-amber-300">
                          {keyPerKey?.live_override === true
                            ? t('streams.liveOverrideOnBadge')
                            : t('streams.liveOverrideOffBadge')}
                        </span>
                      {:else if chipDisabled}
                        <span class="shrink-0 text-[10px] font-medium whitespace-nowrap text-zinc-500">
                          {stateMeta.label}
                        </span>
                      {:else}
                        <span class="sr-only"> ({stateMeta.label})</span>
                      {/if}
                    </span>
                  {/each}
                </div>
              {/if}
            </div>

            <!-- Footer Actions -->
            <div class="mt-auto flex flex-wrap items-center justify-end gap-1.5 border-t border-white/6 pt-2.5 text-xs">
              <button
                type="button"
                onclick={() => openEditKeyModal(item)}
                aria-label={t('targets.editItemAria', { name: formatKeyLabel(item) })}
                class="inline-flex min-h-[32px] cursor-pointer items-center gap-1 rounded-lg px-2.5 font-medium text-zinc-300 transition-colors hover:bg-white/8 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:min-h-[38px]"
              >
                <Icon name="edit" size={13} />
                <span>{t('common.edit')}</span>
              </button>
              <button
                type="button"
                onclick={() => (deleteKeyTarget = item)}
                aria-label={t('targets.deleteItemAria', { name: formatKeyLabel(item) })}
                class="inline-flex min-h-[32px] cursor-pointer items-center gap-1 rounded-lg px-2.5 font-medium text-rose-300 transition-colors hover:bg-rose-500/12 hover:text-rose-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400/70 max-sm:min-h-[38px]"
              >
                <Icon name="trash" size={13} />
                <span>{t('common.delete')}</span>
              </button>
            </div>
          </Card>
        {/each}
      </div>
    {/if}
  </section>
</div>

<!-- Create / Edit Relay Modal -->
<Modal
  open={relayModalOpen}
  title={editingRelay ? t('targets.relayModalEditTitle') : t('targets.relayModalCreateTitle')}
  description={editingRelay ? t('targets.relayModalEditDesc') : t('targets.relayModalCreateDesc')}
  size="lg"
  onclose={() => {
    if (!relaySubmitting) relayModalOpen = false;
  }}
  dismissible={!relaySubmitting}
>
  <form id="relay-form" onsubmit={submitRelayForm} class="space-y-4" novalidate>
    {#if relayFormError}
      <div
        role="alert"
        class="flex items-start gap-2 rounded-xl border border-rose-500/30 bg-rose-500/10 px-3.5 py-2.5 text-xs text-rose-200"
      >
        <Icon name="alert" size={15} class="mt-0.5 shrink-0 text-rose-400" />
        <span>{relayFormError}</span>
      </div>
    {/if}

    {#if editingRelay && boundKeyIds(editingRelay).length > 1}
      <div
        class="flex items-start gap-2 rounded-xl border border-violet-500/25 bg-violet-500/10 px-3.5 py-2.5 text-xs leading-relaxed text-violet-200"
      >
        <Icon name="info" size={15} class="mt-0.5 shrink-0 text-violet-300" />
        <span>
          {tPlural(
            boundKeyIds(editingRelay).length,
            'targets.relaySharedWarning_one',
            'targets.relaySharedWarning_other',
            { keys: formatBoundKeysSummary(editingRelay) }
          )}
        </span>
      </div>
    {/if}

    <!-- Platform presets -->
    <div class="space-y-2">
      <span class="block text-sm font-medium text-zinc-200">{t('targets.platformPresetLabel')}</span>
      <div class="grid grid-cols-2 gap-2 sm:grid-cols-3 lg:grid-cols-6" role="group" aria-label={t('targets.platformPresetGroupAria')}>
        {#each PLATFORM_PRESETS as preset (preset.id)}
          {const selected = $derived(relayPlatform === preset.id)}
          <button
            type="button"
            onclick={() => applyPreset(preset.id)}
            aria-pressed={selected}
            class={`relative flex min-h-[48px] cursor-pointer items-center gap-2.5 rounded-xl border px-3 py-2 text-left transition-all duration-150 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 sm:min-h-[78px] sm:flex-col sm:justify-center sm:gap-1.5 sm:px-2 sm:py-2.5 sm:text-center ${
              selected
                ? 'border-emerald-400/60 bg-emerald-500/12 text-zinc-50 ring-1 ring-emerald-400/25'
                : 'border-white/10 bg-zinc-900/75 text-zinc-300 hover:border-white/22 hover:bg-zinc-900 hover:text-zinc-100'
            }`}
          >
            <span
              class={`flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border transition-colors sm:h-9 sm:w-9 ${platformIconWellClass(preset.id, selected)}`}
            >
              <PlatformIcon platform={preset.id} size={20} colored />
            </span>
            <span class="min-w-0 truncate text-xs font-medium">{getPlatformLabel(preset.id)}</span>
            {#if selected}
              <span
                aria-hidden="true"
                class="ml-auto inline-flex h-4 w-4 shrink-0 items-center justify-center rounded-full bg-emerald-500 text-zinc-950 sm:absolute sm:top-1.5 sm:right-1.5 sm:ml-0"
              >
                <Icon name="check" size={11} strokeWidth={2.5} />
              </span>
            {/if}
          </button>
        {/each}
      </div>
    </div>

    <div class="space-y-1.5">
      <label for="relay-name" class="block text-sm font-medium text-zinc-200">{t('targets.relayNameLabel')}</label>
      <input
        id="relay-name"
        type="text"
        data-autofocus
        bind:value={relayName}
        oninput={() => (relayNameTouched = true)}
        placeholder={t('targets.relayNamePlaceholder')}
        class="block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
      />
    </div>

    <div class="space-y-1.5">
      <label for="relay-url" class="block text-sm font-medium text-zinc-200">
        {t('targets.relayUrlLabel')}
      </label>
      <input
        id="relay-url"
        type="url"
        autocomplete="off"
        spellcheck="false"
        bind:value={relayUrl}
        oninput={() => (relayUrlError = null)}
        placeholder={t('targets.relayUrlPlaceholder')}
        class={`font-mono-num block min-h-[42px] w-full rounded-xl border bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:outline-none focus:ring-2 ${
          relayUrlError
            ? 'border-rose-500/60 focus:border-rose-400 focus:ring-rose-400/25'
            : 'border-white/12 focus:border-emerald-400/60 focus:ring-emerald-400/25'
        }`}
      />
      {#if relayUrlError}
        <p class="text-xs text-rose-300">{relayUrlError}</p>
      {/if}
    </div>

    <div class="space-y-1.5">
      <label for="relay-secret" class="block text-sm font-medium text-zinc-200">
        {t('targets.relaySecretFieldLabel')}
        {#if relayOneTime}
          <span class="ml-1 text-xs font-normal text-sky-300">{t('common.optionalSuffix')}</span>
        {:else if editingOneTimeWithoutSecret}
          <span class="ml-1 text-xs font-normal text-amber-300">{t('common.requiredSuffix')}</span>
        {/if}
      </label>
      <div class="relative">
        <input
          id="relay-secret"
          type={relayShowSecret ? 'text' : 'password'}
          autocomplete="new-password"
          spellcheck="false"
          bind:value={relaySecret}
          placeholder={editingRelay
            ? editingOneTimeWithoutSecret
              ? relayOneTime
                ? t('targets.relaySecretPlaceholderEditOneTimeEmpty')
                : t('targets.relaySecretPlaceholderEditOneTimeDisable')
              : t('targets.relaySecretPlaceholderEditKeep')
            : relayOneTime
              ? t('targets.relaySecretPlaceholderCreateOneTime')
              : t('targets.relaySecretPlaceholderCreate')}
          class="font-mono-num block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 pr-11 pl-3.5 text-sm text-zinc-100 placeholder:font-sans placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
        />
        <button
          type="button"
          onclick={() => (relayShowSecret = !relayShowSecret)}
          aria-label={relayShowSecret ? t('targets.hideSecretAria') : t('targets.showSecretAria')}
          aria-pressed={relayShowSecret}
          class="absolute inset-y-0 right-0 flex w-11 cursor-pointer items-center justify-center rounded-r-xl text-zinc-400 transition-colors hover:text-zinc-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/60"
        >
          <Icon name={relayShowSecret ? 'eye-off' : 'eye'} size={16} />
        </button>
      </div>
    </div>

    <div class="flex items-start justify-between gap-4 rounded-xl border border-white/8 bg-zinc-900/60 px-4 py-3">
      <div class="min-w-0">
        <div class="text-sm font-medium text-zinc-200">{t('targets.oneTimeTitle')}</div>
        <div class="mt-0.5 text-xs leading-relaxed text-zinc-400">
          {t('targets.oneTimeDesc')}
        </div>
      </div>
      <div class="pt-0.5">
        <Toggle
          checked={relayOneTime}
          label={t('targets.oneTimeTitle')}
          onchange={(next) => {
            relayOneTime = next;
            relayOneTimeTouched = true;
          }}
        />
      </div>
    </div>

    <div class="flex items-center justify-between gap-4 rounded-xl border border-white/8 bg-zinc-900/60 px-4 py-3">
      <div>
        <div class="text-sm font-medium text-zinc-200">{t('targets.enableRelayTitle')}</div>
        <div class="text-xs text-zinc-400">{t('targets.enableRelayDesc')}</div>
      </div>
      <Toggle
        checked={relayEnabled}
        label={t('targets.enableRelayAria')}
        onchange={(next) => (relayEnabled = next)}
      />
    </div>

    <!-- Create-only: owner selector (admin) & applied stream keys checkboxes -->
    {#if !editingRelay}
      {#if authStore.isAdmin && users.length > 0}
        <div class="space-y-1.5">
          <label for="relay-owner" class="block text-sm font-medium text-zinc-200">{t('common.owner')}</label>
          <select
            id="relay-owner"
            bind:value={relayOwnerId}
            class="block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
          >
            {#each users as u (u.id)}
              <option value={String(u.id)}>
                {t('targets.ownerOption', {
                  username: u.username,
                  role: u.role === 'admin' ? t('common.role.admin') : t('common.role.user')
                })}
              </option>
            {/each}
          </select>
        </div>
      {/if}

      <div class="space-y-2 rounded-xl border border-white/8 bg-zinc-900/50 p-4">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <span class="text-sm font-medium text-zinc-200">{t('targets.appliedKeysLabel')}</span>
          {#if keys.length > 1}
            <span class="text-xs text-zinc-400">{t('targets.createKeysHint')}</span>
          {/if}
        </div>

        {#if keys.length === 0}
          <p class="text-xs leading-relaxed text-zinc-400">
            {t('targets.createKeysEmpty')}
          </p>
        {:else}
          <div class="max-h-52 space-y-1.5 overflow-y-auto pr-0.5">
            {#each keys as k (k.id)}
              {const checked = $derived(relayCreateKeyIds.includes(k.id))}
              {const kLive = $derived(isKeyLive(k))}
              {const kReconnecting = $derived(kLive ? reconnectingStreamForKey(k.id) : null)}
              <label
                class={`flex cursor-pointer items-center gap-3 rounded-xl border px-3 py-2.5 transition-colors has-[:focus-visible]:ring-2 has-[:focus-visible]:ring-emerald-400/70 ${
                  checked
                    ? 'border-emerald-500/40 bg-emerald-500/10'
                    : 'border-white/8 bg-zinc-950/60 hover:border-white/18'
                }`}
              >
                <input
                  type="checkbox"
                  {checked}
                  onchange={() => toggleCreateRelayKey(k.id)}
                  class="h-4 w-4 shrink-0 cursor-pointer accent-emerald-500"
                />
                <div class="min-w-0 flex-1">
                  <div class="flex flex-wrap items-center gap-2">
                    <span class="truncate text-sm font-medium text-zinc-100">
                      {formatKeyLabel(k)}
                    </span>
                    {#if kLive}
                      {#if kReconnecting}
                        <span class="tabular-nums inline-flex shrink-0 items-center gap-1 rounded-full border border-amber-500/35 bg-amber-500/12 px-1.5 py-0 text-[10px] font-semibold whitespace-nowrap text-amber-300">
                          <span class="h-1.5 w-1.5 rounded-full bg-amber-400" aria-hidden="true"></span>
                          <span>{formatReconnectingBadge(kReconnecting.grace_until)}</span>
                        </span>
                      {:else}
                        <span class="inline-flex shrink-0 items-center gap-1 rounded-full border border-emerald-500/35 bg-emerald-500/12 px-1.5 py-0 text-[10px] font-semibold text-emerald-300">
                          <span class="h-1.5 w-1.5 rounded-full bg-emerald-400" aria-hidden="true"></span>
                          <span>{t('common.live')}</span>
                        </span>
                      {/if}
                    {/if}
                  </div>
                  <div class="mt-0.5 flex flex-wrap items-center gap-x-2 text-[11px] text-zinc-400">
                    <span class="font-mono-num">app: {k.app_name}</span>
                    {#if authStore.isAdmin}
                      <span class="text-zinc-600">·</span>
                      <span>{t('common.owner')} {k.username}</span>
                    {/if}
                  </div>
                </div>
              </label>
            {/each}
          </div>

          {#if createRelayHasLiveSelection}
            <p class="text-[11px] text-emerald-300/90">
              {t('targets.createKeysLiveNote')}
            </p>
          {/if}
        {/if}
      </div>
    {/if}
  </form>

  {#snippet footer()}
    <button
      type="button"
      disabled={relaySubmitting}
      onclick={() => (relayModalOpen = false)}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50"
    >
      {t('common.cancel')}
    </button>
    <button
      type="submit"
      form="relay-form"
      disabled={relaySubmitting}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:opacity-60"
    >
      {#if relaySubmitting}
        <Icon name="spinner" size={16} />
      {/if}
      <span>{editingRelay ? t('common.saveChanges') : t('targets.relaySubmitCreate')}</span>
    </button>
  {/snippet}
</Modal>

<!-- Select Stream Keys Modal (per relay target) -->
<Modal
  open={bindingTargetRelay !== null}
  title={t('targets.bindingTitle')}
  description={bindingTargetRelay
    ? t('targets.bindingDesc', { name: bindingTargetRelay.name })
    : undefined}
  onclose={closeBindingModal}
  dismissible={!bindingSubmitting && !bindingConfirmRemoveLive}
>
  {#if bindingTargetRelay}
    <form id="binding-form" onsubmit={requestSubmitBindings} class="space-y-4" novalidate>
      {#if bindingError}
        <div
          role="alert"
          class="flex items-start gap-2 rounded-xl border border-rose-500/30 bg-rose-500/10 px-3.5 py-2.5 text-xs text-rose-200"
        >
          <Icon name="alert" size={15} class="mt-0.5 shrink-0 text-rose-400" />
          <span>{bindingError}</span>
        </div>
      {/if}

      {#if bindingLoading}
        <div
          class="flex items-center justify-center gap-2 rounded-xl border border-white/8 bg-zinc-950/45 px-4 py-8 text-xs text-zinc-400"
        >
          <Icon name="spinner" size={16} />
          <span>{t('targets.bindingLoading')}</span>
        </div>
      {:else}
        {#if !bindingTargetCanManage}
          <div
            class="flex items-start gap-2 rounded-xl border border-sky-500/25 bg-sky-500/10 px-3.5 py-2.5 text-xs leading-relaxed text-sky-200"
          >
            <Icon name="info" size={15} class="mt-0.5 shrink-0 text-sky-400" />
            <span>{t('targets.bindingForeignNotice')}</span>
          </div>
        {:else if !authStore.isAdmin && bindingHiddenKeyCount > 0}
          <div
            class="flex items-start gap-2 rounded-xl border border-white/10 bg-zinc-900/70 px-3.5 py-2.5 text-xs leading-relaxed text-zinc-300"
          >
            <Icon name="info" size={15} class="mt-0.5 shrink-0 text-zinc-400" />
            <span>
              {tPlural(
                bindingHiddenKeyCount,
                'targets.bindingHiddenNotice_one',
                'targets.bindingHiddenNotice_other'
              )}
            </span>
          </div>
        {/if}

      {#if keys.length === 0}
        <div
          class="flex flex-col items-center justify-center rounded-xl border border-dashed border-white/12 bg-zinc-950/45 px-6 py-8 text-center"
        >
          <div
            class="mb-3 flex h-11 w-11 items-center justify-center rounded-2xl border border-white/10 bg-zinc-900 text-zinc-400"
          >
            <Icon name="keys" size={20} />
          </div>
          <p class="text-sm font-medium text-zinc-100">{t('targets.bindingNoKeysTitle')}</p>
          <p class="mt-1 text-xs text-zinc-400">{t('targets.bindingNoKeysDesc')}</p>
          <button
            type="button"
            onclick={() => {
              bindingTargetRelay = null;
              bindingSelectedKeyIds = [];
              bindingError = null;
              openCreateKeyModal();
            }}
            class="mt-4 inline-flex min-h-[38px] cursor-pointer items-center gap-1.5 rounded-xl border border-white/12 bg-zinc-900 px-4 text-xs font-medium text-zinc-200 transition-colors hover:border-white/22 hover:bg-zinc-800 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
          >
            <Icon name="plus" size={14} />
            <span>{t('targets.addKey')}</span>
          </button>
        </div>
      {:else if bindingCandidateKeys.length === 0}
        <p class="rounded-xl border border-white/8 bg-zinc-900/60 px-4 py-5 text-center text-xs text-zinc-400">
          {t('targets.bindingNoAdjustable')}
        </p>
      {:else}
        <div class="max-h-72 space-y-2 overflow-y-auto pr-0.5">
          {#each bindingCandidateKeys as k (k.id)}
            {const checked = $derived(bindingSelectedKeyIds.includes(k.id))}
            {const kLive = $derived(isKeyLive(k))}
            {const kReconnecting = $derived(kLive ? reconnectingStreamForKey(k.id) : null)}
            <label
              class={`flex cursor-pointer items-center gap-3 rounded-xl border px-3.5 py-3 transition-colors has-[:focus-visible]:ring-2 has-[:focus-visible]:ring-emerald-400/70 ${
                checked
                  ? 'border-emerald-500/40 bg-emerald-500/10'
                  : 'border-white/8 bg-zinc-950/60 hover:border-white/18'
              }`}
            >
              <input
                type="checkbox"
                {checked}
                disabled={bindingSubmitting}
                onchange={() => toggleBindingKey(k.id)}
                class="h-4 w-4 shrink-0 cursor-pointer accent-emerald-500 disabled:cursor-not-allowed"
              />
              <div class="min-w-0 flex-1">
                <div class="flex flex-wrap items-center gap-2">
                  <span class="truncate text-sm font-medium text-zinc-100">
                    {formatKeyLabel(k)}
                  </span>
                  {#if kLive}
                    {#if kReconnecting}
                      <span class="tabular-nums inline-flex shrink-0 items-center gap-1 rounded-full border border-amber-500/35 bg-amber-500/12 px-2 py-0.5 text-[10px] font-semibold whitespace-nowrap text-amber-300">
                        <span class="h-1.5 w-1.5 rounded-full bg-amber-400" aria-hidden="true"></span>
                        <span>{formatReconnectingBadge(kReconnecting.grace_until)}</span>
                      </span>
                    {:else}
                      <span class="inline-flex shrink-0 items-center gap-1 rounded-full border border-emerald-500/35 bg-emerald-500/12 px-2 py-0.5 text-[10px] font-semibold text-emerald-300">
                        <span class="h-1.5 w-1.5 rounded-full bg-emerald-400" aria-hidden="true"></span>
                        <span>{t('common.live')}</span>
                      </span>
                    {/if}
                  {/if}
                </div>
                <div class="mt-0.5 flex flex-wrap items-center gap-x-2 text-xs text-zinc-400">
                  <span class="font-mono-num">app: {k.app_name}</span>
                  {#if authStore.isAdmin}
                    <span class="text-zinc-600">·</span>
                    <span>{t('common.owner')} {k.username}</span>
                  {/if}
                </div>
              </div>
            </label>
          {/each}
        </div>
      {/if}

      {#if bindingRemovedLiveKeys.length > 0}
        <div
          role="alert"
          class="flex items-start gap-2 rounded-xl border border-amber-500/30 bg-amber-500/10 px-3.5 py-2.5 text-xs leading-relaxed text-amber-200"
        >
          <Icon name="alert" size={15} class="mt-0.5 shrink-0 text-amber-400" />
          <span>
            {t('targets.bindingRemoveLiveWarning', {
              keys: bindingRemovedLiveKeys.map((k) => formatKeyLabel(k)).join(t('common.listSeparator'))
            })}
          </span>
        </div>
      {/if}
      {/if}
    </form>
  {/if}

  {#snippet footer()}
    <button
      type="button"
      disabled={bindingSubmitting}
      onclick={closeBindingModal}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50"
    >
      {t('common.cancel')}
    </button>
    {#if !bindingLoading && bindingCandidateKeys.length > 0}
      <button
        type="submit"
        form="binding-form"
        disabled={bindingSubmitting}
        class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:opacity-60"
      >
        {#if bindingSubmitting}
          <Icon name="spinner" size={16} />
        {/if}
        <span>{t('targets.bindingSubmit')}</span>
      </button>
    {/if}
  {/snippet}
</Modal>

<!-- Set One-Time Relay Secret Modal -->
<Modal
  open={secretModalRelay !== null}
  title={t('targets.secretModalTitle')}
  size="sm"
  onclose={closeSecretModal}
  dismissible={!secretModalSubmitting}
>
  {#if secretModalRelay}
    <form id="relay-secret-form" onsubmit={submitSecretForm} class="space-y-4" novalidate>
      <div class="flex flex-wrap items-center gap-2 rounded-xl border border-white/8 bg-zinc-900/65 px-3.5 py-2.5">
        <PlatformBadge platform={secretModalRelay.platform} />
        <span class="min-w-0 truncate text-sm font-semibold text-zinc-100">
          {secretModalRelay.name}
        </span>
        <StatusBadge state={secretModalRelay.state} class="ml-auto" />
      </div>

      <p class="text-xs leading-relaxed text-zinc-400">
        {#if !secretModalRelay.is_enabled}
          {t('targets.secretModalDescDisabled')}
        {:else if secretModalHasAnyLive}
          {t('targets.secretModalDescLive', {
            keys: liveBoundKeysLabel(secretModalLiveBoundIds)
          })}
        {:else}
          {t('targets.secretModalDescDefault')}
        {/if}
      </p>

      {#if secretModalError}
        <div
          role="alert"
          class="flex items-start gap-2 rounded-xl border border-rose-500/30 bg-rose-500/10 px-3.5 py-2.5 text-xs text-rose-200"
        >
          <Icon name="alert" size={15} class="mt-0.5 shrink-0 text-rose-400" />
          <span>{secretModalError}</span>
        </div>
      {/if}

      <div class="space-y-1.5">
        <label for="one-time-relay-secret" class="block text-sm font-medium text-zinc-200">
          {t('targets.secretModalFieldLabel')}
        </label>
        <div class="relative">
          <input
            id="one-time-relay-secret"
            type={secretModalShow ? 'text' : 'password'}
            autocomplete="new-password"
            spellcheck="false"
            data-autofocus
            bind:value={secretModalValue}
            oninput={() => (secretModalError = null)}
            placeholder={t('targets.secretModalPlaceholder')}
            class="font-mono-num block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 pr-11 pl-3.5 text-sm text-zinc-100 placeholder:font-sans placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
          />
          <button
            type="button"
            onclick={() => (secretModalShow = !secretModalShow)}
            aria-label={secretModalShow ? t('targets.secretModalHideAria') : t('targets.secretModalShowAria')}
            aria-pressed={secretModalShow}
            class="absolute inset-y-0 right-0 flex w-11 cursor-pointer items-center justify-center rounded-r-xl text-zinc-400 transition-colors hover:text-zinc-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/60"
          >
            <Icon name={secretModalShow ? 'eye-off' : 'eye'} size={16} />
          </button>
        </div>
      </div>
    </form>
  {/if}

  {#snippet footer()}
    <button
      type="button"
      disabled={secretModalSubmitting}
      onclick={closeSecretModal}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50"
    >
      {t('common.cancel')}
    </button>
    <button
      type="submit"
      form="relay-secret-form"
      disabled={secretModalSubmitting}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:opacity-60"
    >
      {#if secretModalSubmitting}
        <Icon name="spinner" size={16} />
      {/if}
      <span>{t('targets.secretModalSubmit')}</span>
    </button>
  {/snippet}
</Modal>

<!-- Create / Edit Stream Key Modal -->
<Modal
  open={keyModalOpen}
  title={editingKey ? t('targets.keyModalEditTitle') : t('targets.keyModalCreateTitle')}
  description={editingKey ? t('targets.keyModalEditDesc') : t('targets.keyModalCreateDesc')}
  onclose={() => {
    if (!keySubmitting) keyModalOpen = false;
  }}
  dismissible={!keySubmitting}
>
  <form id="stream-key-form" onsubmit={submitKeyForm} class="space-y-4" novalidate>
    {#if keyFormError}
      <div
        role="alert"
        class="flex items-start gap-2 rounded-xl border border-rose-500/30 bg-rose-500/10 px-3.5 py-2.5 text-xs text-rose-200"
      >
        <Icon name="alert" size={15} class="mt-0.5 shrink-0 text-rose-400" />
        <span>{keyFormError}</span>
      </div>
    {/if}

    {#if editingKeyWillDisconnect}
      <div
        role="alert"
        class="flex items-start gap-2 rounded-xl border border-amber-500/30 bg-amber-500/10 px-3.5 py-2.5 text-xs leading-relaxed text-amber-200"
      >
        <Icon name="alert" size={15} class="mt-0.5 shrink-0 text-amber-400" />
        <span>
          {t('targets.keyModalLiveWarning')}
        </span>
      </div>
    {/if}

    <div class="space-y-1.5">
      <label for="sk-title" class="block text-sm font-medium text-zinc-200">{t('targets.keyTitleLabel')}</label>
      <input
        id="sk-title"
        type="text"
        bind:value={keyTitle}
        placeholder={t('targets.keyTitlePlaceholder')}
        data-autofocus
        class="block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
      />
    </div>

    <div class="space-y-1.5">
      <label for="sk-app" class="block text-sm font-medium text-zinc-200">{t('targets.keyAppLabel')}</label>
      <input
        id="sk-app"
        type="text"
        bind:value={keyAppName}
        placeholder="live"
        class="font-mono-num block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
      />
    </div>

    <div class="space-y-1.5">
      <label for="sk-secret" class="block text-sm font-medium text-zinc-200">
        {editingKey ? t('targets.keySecretEditLabel') : t('targets.keySecretCreateLabel')}
      </label>
      {#if editingKey}
        <div class="flex flex-wrap items-center gap-2">
          <input
            id="sk-secret"
            type="text"
            autocomplete="off"
            spellcheck="false"
            bind:value={keyCustomSecret}
            placeholder={t('targets.keySecretEditPlaceholder')}
            class="font-mono-num block min-h-[42px] min-w-0 flex-1 rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
          />
          <button
            type="button"
            onclick={handleRegenerateKey}
            class="inline-flex min-h-[42px] shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/12 bg-zinc-900 px-3 text-xs font-medium whitespace-nowrap text-zinc-200 transition-colors hover:border-white/22 hover:bg-zinc-800 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
          >
            <Icon name="refresh" size={14} />
            <span>{t('targets.regenerate')}</span>
          </button>
        </div>
        <p class="text-xs leading-relaxed text-zinc-400">
          {t('targets.regenerateHintPrefix')}<span class="font-mono-num text-zinc-300">sk_</span>{t('targets.regenerateHintSuffix')}
        </p>
      {:else}
        <input
          id="sk-secret"
          type="text"
          autocomplete="off"
          spellcheck="false"
          bind:value={keyCustomSecret}
          placeholder={t('targets.keySecretCreatePlaceholder')}
          class="font-mono-num block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
        />
      {/if}
    </div>

    {#if authStore.isAdmin && !editingKey && users.length > 0}
      <div class="space-y-1.5">
        <label for="sk-owner" class="block text-sm font-medium text-zinc-200">{t('targets.keyOwnerLabel')}</label>
        <select
          id="sk-owner"
          bind:value={keyOwnerId}
          class="block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
        >
          {#each users as u (u.id)}
            <option value={String(u.id)}>
              {t('targets.ownerOption', {
                username: u.username,
                role: u.role === 'admin' ? t('common.role.admin') : t('common.role.user')
              })}
            </option>
          {/each}
        </select>
      </div>
    {/if}

    <div class="flex items-center justify-between rounded-xl border border-white/8 bg-zinc-900/60 px-4 py-3">
      <div>
        <div class="text-sm font-medium text-zinc-200">{t('targets.enableKeyTitle')}</div>
        <div class="text-xs text-zinc-400">{t('targets.enableKeyDesc')}</div>
      </div>
      <Toggle
        checked={keyEnabled}
        label={t('targets.enableKeyAria')}
        onchange={(next) => (keyEnabled = next)}
      />
    </div>

    <div class="flex items-start justify-between gap-4 rounded-xl border border-white/8 bg-zinc-900/60 px-4 py-3">
      <div class="min-w-0">
        <div class="text-sm font-medium text-zinc-200">{t('targets.recordKeyTitle')}</div>
        <div class="mt-0.5 text-xs leading-relaxed text-zinc-400">{t('targets.recordKeyDesc')}</div>
        {#if serverRecordDisabled}
          <div class="mt-1.5 flex items-start gap-1.5 text-xs leading-relaxed text-amber-300/90">
            <Icon name="info" size={13} class="mt-0.5 shrink-0 text-amber-400" />
            <span>{t('targets.recordKeyServerDisabledHint')}</span>
          </div>
        {/if}
      </div>
      <div class="pt-0.5">
        <Toggle
          checked={keyRecordEnabled}
          label={t('targets.recordKeyAria')}
          onchange={(next) => (keyRecordEnabled = next)}
        />
      </div>
    </div>
  </form>

  {#snippet footer()}
    <button
      type="button"
      disabled={keySubmitting}
      onclick={() => (keyModalOpen = false)}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50"
    >
      {t('common.cancel')}
    </button>
    <button
      type="submit"
      form="stream-key-form"
      disabled={keySubmitting}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:opacity-60"
    >
      {#if keySubmitting}
        <Icon name="spinner" size={16} />
      {/if}
      <span>{editingKey ? t('common.saveChanges') : t('targets.keySubmitCreate')}</span>
    </button>
  {/snippet}
</Modal>

<!-- Confirm Remove Live Keys from Relay Target -->
<ConfirmDialog
  open={bindingConfirmRemoveLive}
  title={t('targets.confirmRemoveLiveTitle')}
  message={bindingTargetRelay
    ? t('targets.confirmRemoveLiveMsg', {
        keys: bindingRemovedLiveKeys.map((k) => formatKeyLabel(k)).join(t('common.listSeparator')),
        name: bindingTargetRelay.name
      })
    : ''}
  confirmLabel={t('targets.confirmRemoveLiveBtn')}
  tone="warning"
  busy={bindingSubmitting}
  onconfirm={executeSubmitBindings}
  oncancel={() => {
    if (!bindingSubmitting) bindingConfirmRemoveLive = false;
  }}
/>

<!-- Delete Relay Target Confirm -->
<ConfirmDialog
  open={deleteRelayTarget !== null}
  title={t('targets.confirmDeleteRelayTitle')}
  message={deleteRelayTarget
    ? boundKeyIds(deleteRelayTarget).length > 0
      ? tPlural(
          boundKeyIds(deleteRelayTarget).length,
          'targets.confirmDeleteRelayMsgBound_one',
          'targets.confirmDeleteRelayMsgBound_other',
          {
            name: deleteRelayTarget.name,
            keys: formatBoundKeysSummary(deleteRelayTarget)
          }
        )
      : t('targets.confirmDeleteRelayMsgUnbound', { name: deleteRelayTarget.name })
    : ''}
  confirmLabel={t('common.confirmDelete')}
  busy={deletingRelay}
  onconfirm={confirmDeleteRelay}
  oncancel={() => {
    if (!deletingRelay) deleteRelayTarget = null;
  }}
/>

<!-- Delete Stream Key Confirm -->
<ConfirmDialog
  open={deleteKeyTarget !== null}
  title={t('targets.confirmDeleteKeyTitle')}
  message={deleteKeyTarget
    ? t('targets.confirmDeleteKeyMsg', { name: formatKeyLabel(deleteKeyTarget) })
    : ''}
  confirmLabel={t('common.confirmDelete')}
  busy={deletingKey}
  onconfirm={confirmDeleteKey}
  oncancel={() => {
    if (!deletingKey) deleteKeyTarget = null;
  }}
/>

<!-- Disable Live Stream Key Confirm -->
<ConfirmDialog
  open={disableKeyTarget !== null}
  title={t('targets.confirmDisableKeyTitle')}
  message={disableKeyTarget
    ? t('targets.confirmDisableKeyMsg', { name: formatKeyLabel(disableKeyTarget) })
    : ''}
  confirmLabel={t('targets.confirmDisableKeyBtn')}
  tone="warning"
  busy={disableKeyTarget ? Boolean(keyTogglePendingIds[disableKeyTarget.id]) : false}
  onconfirm={() => {
    if (disableKeyTarget) executeToggleKey(disableKeyTarget, false);
  }}
  oncancel={() => (disableKeyTarget = null)}
/>

<!-- Broadcast Setup Wizard -->
<BroadcastWizard
  open={wizardOpen}
  initialKeyId={wizardKeyId}
  onclose={() => {
    wizardOpen = false;
    wizardKeyId = null;
  }}
  onapplied={handleWizardApplied}
/>
