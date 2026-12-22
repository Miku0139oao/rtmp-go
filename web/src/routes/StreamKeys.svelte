<script lang="ts">
  import { onMount, untrack } from 'svelte';
  import { api, ApiError } from '../lib/api';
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
    formatBitrate,
    formatBytes,
    generateStreamKey,
    maskSecret,
    relayErrorHint,
    validateAppName,
    validateRtmpUrl
  } from '../lib/format';
  import { authStore } from '../lib/stores/auth.svelte';
  import { relaysStore } from '../lib/stores/relays.svelte';
  import { streamsStore } from '../lib/stores/streams.svelte';
  import { toast } from '../lib/stores/toast.svelte';
  import {
    PLATFORM_PRESETS,
    RELAY_STATE_META,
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

  // Admin user list for owner selector & display
  let users = $state<User[]>([]);

  // Monotonic request counters so slow earlier responses never overwrite newer state
  let relaysRequestSeq = 0;
  let keysRequestSeq = 0;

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

  function isKeyLive(item: StreamKey): boolean {
    return item.is_enabled && (liveStreamByKeyId.has(item.id) || item.is_live);
  }

  function formatKeyLabel(item: StreamKey): string {
    return item.title || maskSecret(item.stream_key);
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
    if (visible.length > 0 && hidden > 0) {
      return `${visible.join('、')} 及其他 ${hidden} 把金鑰`;
    }
    if (visible.length > 0) {
      return visible.join('、');
    }
    if (hidden > 0) {
      return `其他 ${hidden} 把金鑰`;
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
        return `金鑰 #${id}`;
      })
      .join('、');
  }

  // Merge live WS relay runtime stats from the lowest live bound stream key id
  // (matching backend target-level state semantics). Config fields always come
  // from the REST row so a slightly older WS tick never reverts edits.
  const displayRelays = $derived.by(() => {
    if (liveStreamByKeyId.size === 0) return relays;
    return relays.map((r) => {
      const sortedIds = [...boundKeyIds(r)].sort((a, b) => a - b);
      for (const keyId of sortedIds) {
        const live = liveStreamByKeyId.get(keyId);
        if (!live) continue;
        const runtime = live.relays.find((lr) => lr.id === r.id);
        if (runtime) {
          return {
            ...r,
            state: runtime.state,
            dropped_frames: runtime.dropped_frames,
            reconnect_count: runtime.reconnect_count,
            last_error: runtime.last_error,
            bytes_sent: runtime.bytes_sent,
            bitrate_kbps: runtime.bitrate_kbps,
            queue_len: runtime.queue_len
          };
        }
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

  // Chips on a key card show that key's own relay state: when a key is offline
  // it is offline even if another bound key is relaying the same shared target.
  function relayStateForKey(keyId: number, relay: Relay, keyLive: boolean): RelayState {
    const live = liveStreamByKeyId.get(keyId);
    if (live) {
      const runtime = live.relays.find((lr) => lr.id === relay.id);
      if (runtime) return runtime.state;
    }
    if (!relay.is_enabled) return 'disabled';
    if (relay.is_one_time && relay.stream_secret === '') return 'awaiting_secret';
    if (live || keyLive) return 'connecting';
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
        await loadRelays();
        return;
      }
      revealedSecrets = { ...revealedSecrets, [relay.id]: fullSecret };
      const existing = secretTimers.get(relay.id);
      if (existing) clearTimeout(existing);
      const timer = setTimeout(() => hideSecret(relay.id), 30_000);
      secretTimers.set(relay.id, timer);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '無法讀取完整推流碼');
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
      serverInfoError = err instanceof Error ? err.message : '無法取得伺服器推流位址設定';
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
      relaysError = err instanceof Error ? err.message : '無法載入轉推目標清單';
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
      keysError = err instanceof Error ? err.message : '無法載入推流金鑰清單';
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

  async function refreshAll() {
    await Promise.all([loadRelays(), loadKeys(), streamsStore.fetch()]);
  }

  onMount(() => {
    loadServerInfo();
    loadRelays();
    loadKeys();
    loadUsersIfAdmin();
    streamsStore.fetch();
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
    return () => {
      clearInterval(serverInfoTimer);
      clearAllRevealedSecrets();
      clearAllKeySecretTimers();
    };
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
        loadRelays();
        loadKeys();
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
        relayName = preset.defaultName;
      }
    }
  }

  function openCreateRelayModal() {
    editingRelay = null;
    relayPlatform = 'youtube';
    const preset = PLATFORM_PRESETS.find((p) => p.id === 'youtube');
    relayName = preset?.defaultName ?? '';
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
      relayFormError = '請輸入轉推目標名稱';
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
          ? '關閉一次性串流前，請先輸入推流碼（Stream Key / Secret）'
          : '請輸入平台推流碼（Stream Key / Secret）';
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
        toast.success(`已更新轉推目標「${trimmedName}」`);
        relayModalOpen = false;
        await Promise.all([loadRelays(), loadKeys()]);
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
            ? `已新增轉推目標「${trimmedName}」並套用到 ${selectedKeyIds.length} 把金鑰`
            : `已新增轉推目標「${trimmedName}」`
        );
        relayModalOpen = false;
        await Promise.all([loadRelays(), loadKeys(), streamsStore.fetch()]);
      }
    } catch (err) {
      relayFormError = err instanceof Error ? err.message : '儲存轉推目標失敗';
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
        updated.is_enabled ? `已啟用轉推「${relay.name}」` : `已停用轉推「${relay.name}」`
      );
      await Promise.all([loadRelays(), loadKeys()]);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '切換轉推開關失敗');
    }
  }

  async function handleRestartRelay(relay: Relay) {
    if (!canManageRelay(relay)) return;
    try {
      const res = await relaysStore.restart(relay.id);
      if (res.restarted) {
        toast.success(`已觸發「${relay.name}」強制重連`);
      } else {
        toast.warning(`「${relay.name}」目前未在線或已停用，未執行重連`);
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '強制重連失敗');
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
      toast.success(`已刪除轉推目標「${target.name}」`);
      deleteRelayTarget = null;
      await Promise.all([loadRelays(), loadKeys(), streamsStore.fetch()]);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '刪除轉推目標失敗');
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
        toast.error('無法載入最新的轉推目標與推流金鑰，請稍後再試');
        return;
      }
      const freshRelay = freshRelays.find((r) => r.id === relay.id);
      if (!freshRelay) {
        bindingTargetRelay = null;
        toast.error(`轉推目標「${relay.name}」已不存在或你已無權檢視`);
        await Promise.all([loadKeys(), streamsStore.fetch()]);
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
              ? `已清除「${target.name}」套用的推流金鑰`
              : `已移除可管理的金鑰；「${target.name}」仍套用至其他使用者的 ${remainingBound} 把金鑰`
            : `已將你的推流金鑰從「${target.name}」移除`
        );
      } else {
        toast.success(`已更新「${target.name}」套用的推流金鑰（${submittedIds.length} 把）`);
      }
      await Promise.all([loadRelays(), loadKeys(), streamsStore.fetch()]);
    } catch (err) {
      bindingConfirmRemoveLive = false;
      const msg = err instanceof Error ? err.message : '更新套用的推流金鑰失敗';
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
      secretModalError = '請輸入本次串流碼';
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
          ? `已設定「${target.name}」本次串流碼，正在啟動/重新連線轉推`
          : `已設定「${target.name}」本次串流碼`
      );
      secretModalRelay = null;
      secretModalValue = '';
      secretModalShow = false;
      await Promise.all([loadRelays(), loadKeys()]);
    } catch (err) {
      secretModalError = err instanceof Error ? err.message : '設定串流碼失敗';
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
          is_enabled: keyEnabled
        });
        keysRequestSeq += 1;
        hideKeySecret(editingKey.id);
        keys = keys.map((k) => (k.id === res.stream_key.id ? res.stream_key : k));
        toast.success('已儲存推流金鑰變更');
      } else {
        const payload: {
          app_name?: string;
          title?: string;
          stream_key?: string;
          is_enabled?: boolean;
          user_id?: number;
        } = {
          app_name: keyAppName.trim(),
          title: keyTitle.trim(),
          is_enabled: keyEnabled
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
        toast.success('已建立新的推流金鑰');
      }
      keyModalOpen = false;
      await Promise.all([loadKeys(), loadRelays()]);
    } catch (err) {
      keyFormError = err instanceof Error ? err.message : '儲存推流金鑰失敗';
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
          ? `已啟用推流金鑰「${formatKeyLabel(item)}」`
          : `已停用推流金鑰「${formatKeyLabel(item)}」`
      );
      await Promise.all([loadRelays(), loadKeys()]);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '更新推流金鑰狀態失敗');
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
        bound_stream_key_ids: boundKeyIds(r).filter((id) => id !== target.id)
      }));
      toast.success(`已刪除推流金鑰「${formatKeyLabel(target)}」`);
      deleteKeyTarget = null;
      await Promise.all([loadKeys(), loadRelays(), streamsStore.fetch()]);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '刪除推流金鑰失敗');
    } finally {
      deletingKey = false;
    }
  }
</script>

<div class="space-y-8">
  <!-- Header -->
  <div class="flex flex-col gap-4 sm:flex-row sm:items-end sm:justify-between">
    <div class="min-w-0">
      <h1 class="text-2xl font-semibold tracking-tight text-zinc-50">轉推目標</h1>
      <p class="mt-1.5 max-w-2xl text-sm leading-relaxed text-zinc-400">
        建立一次轉推目標，套用到一把或多把推流金鑰；設定與串流碼由所有套用的金鑰共用。推流金鑰與 OBS 設定在下方管理。
      </p>
    </div>

    <button
      type="button"
      onclick={openCreateRelayModal}
      class="inline-flex min-h-[42px] shrink-0 cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 max-sm:w-full"
    >
      <Icon name="plus" size={17} />
      <span>新增轉推目標</span>
    </button>
  </div>

  <!-- Section 1: Relay Targets (primary, full width) -->
  <section aria-label="轉推目標清單" class="space-y-4">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h2 class="text-base font-semibold tracking-tight text-zinc-100">
        轉推目標
        <span class="font-mono-num ml-1 text-sm font-normal text-zinc-400">({displayRelays.length})</span>
      </h2>
      <button
        type="button"
        onclick={refreshAll}
        disabled={relaysLoading && keysLoading}
        class="inline-flex min-h-[34px] cursor-pointer items-center gap-1.5 rounded-lg px-2.5 text-xs font-medium text-zinc-400 transition-colors hover:bg-white/6 hover:text-zinc-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50 max-sm:min-h-[38px]"
      >
        <Icon name={relaysLoading ? 'spinner' : 'refresh'} size={13} />
        <span>更新</span>
      </button>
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
          onclick={loadRelays}
          class="inline-flex min-h-[36px] shrink-0 cursor-pointer items-center gap-1.5 rounded-xl border border-rose-400/30 bg-rose-500/15 px-3 text-xs font-medium text-rose-100 transition-colors hover:bg-rose-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400"
        >
          <Icon name="refresh" size={14} />
          <span>重試</span>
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
        <h3 class="text-base font-semibold text-zinc-100">還沒有轉推目標</h3>
        <p class="mt-2 max-w-md text-sm leading-relaxed text-zinc-400">
          新增 YouTube、Twitch、Facebook 等平台目標，再選擇要用哪把推流金鑰開播。
        </p>
        <button
          type="button"
          onclick={openCreateRelayModal}
          class="mt-6 inline-flex min-h-[42px] cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 max-sm:w-full"
        >
          <Icon name="plus" size={16} />
          <span>新增轉推目標</span>
        </button>
        {#if !keysLoading && !keysError && keys.length === 0}
          <div class="mt-5 flex flex-wrap items-center justify-center gap-2.5 text-xs text-zinc-400">
            <span>目前尚未建立任何推流金鑰，也可以</span>
            <button
              type="button"
              onclick={openCreateKeyModal}
              class="inline-flex min-h-[34px] cursor-pointer items-center gap-1.5 rounded-lg border border-white/12 bg-zinc-900 px-3 text-xs font-medium text-zinc-200 transition-colors hover:border-white/22 hover:bg-zinc-800 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
            >
              <Icon name="key" size={13} />
              <span>先建立推流金鑰</span>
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
          {const relayOwnerName = $derived(userById.get(relay.user_id)?.username)}
          {const boundIds = $derived(boundKeyIds(relay))}
          {const visibleKeys = $derived(visibleBoundKeys(relay))}
          {const hiddenCount = $derived(hiddenBoundKeyCount(relay))}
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
                      一次性
                    </span>
                  {/if}
                  <StatusBadge state={relay.state} />
                </div>

                {#if !canManage}
                  <p class="flex items-center gap-1.5 text-xs text-amber-300/90">
                    <Icon name="lock" size={12} class="shrink-0" />
                    <span>
                      {#if relayOwnerName}
                        由 {relayOwnerName} 建立 · 只能查看
                      {:else}
                        由其他使用者建立 · 只能查看
                      {/if}
                    </span>
                  </p>
                {/if}

                <div class="font-mono-num break-all text-xs text-zinc-400">
                  {relay.rtmp_url}
                </div>
              </div>

              <div class="shrink-0 pt-0.5">
                {#if canManage}
                  <Toggle
                    size="sm"
                    checked={relay.is_enabled}
                    loading={toggling}
                    label={`啟用或停用轉推「${relay.name}」`}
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
                    {relay.is_enabled ? '已啟用' : '已停用'}
                  </span>
                {/if}
              </div>
            </div>

            <!-- Awaiting One-Time Secret Banner -->
            {#if relay.state === 'awaiting_secret'}
              <div
                class="flex flex-col gap-2.5 rounded-xl border border-sky-500/25 bg-sky-500/10 px-3.5 py-2.5 text-xs leading-relaxed text-sky-200 sm:flex-row sm:items-center sm:justify-between"
              >
                <div class="flex min-w-0 items-start gap-2">
                  <Icon name="info" size={14} class="mt-0.5 shrink-0 text-sky-400" />
                  <span class="min-w-0">
                    {#if canManage}
                      一次性串流：請設定本次串流碼，開播後才會轉推。所有套用的金鑰結束直播後會自動清除。
                    {:else}
                      需由目標擁有者設定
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
                    <span>設定本次串流碼</span>
                  </button>
                {/if}
              </div>
            {/if}

            <!-- Secret Row -->
            <div class="space-y-1.5">
              <div class="flex flex-col gap-2 rounded-xl border border-white/8 bg-zinc-950/65 px-3 py-2.5 sm:flex-row sm:items-center">
                <div class="flex min-w-0 flex-1 items-baseline gap-2 sm:items-center">
                  <span class="shrink-0 text-[11px] font-medium text-zinc-400">推流碼</span>
                  {#if isOneTimeMissingSecret && fullSecret === undefined}
                    <span class="min-w-0 flex-1 text-xs text-sky-300/90">
                      尚未設定本次串流碼
                    </span>
                  {:else}
                    <span class="font-mono-num min-w-0 flex-1 break-all text-xs text-zinc-200">
                      {fullSecret !== undefined ? fullSecret : relay.stream_secret || '尚未設定'}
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
                        <span>{fullSecret !== undefined ? '隱藏' : '顯示'}</span>
                      </button>
                    {/if}

                    {#if fullSecret !== undefined}
                      <CopyButton
                        value={fullSecret}
                        label="複製推流碼"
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
                        <span>{needsOneTimeSecret ? '設定本次串流碼' : '更換串流碼'}</span>
                      </button>
                    {/if}
                  </div>
                {/if}
              </div>

              {#if fullSecret !== undefined}
                <p class="px-1 text-[11px] text-amber-300/90">
                  已顯示完整推流碼，將於 30 秒後自動隱藏。
                </p>
              {/if}
            </div>

            <!-- Applied Stream Keys Section -->
            <div class="space-y-2.5 rounded-xl border border-white/8 bg-zinc-950/40 px-3.5 py-3">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <span class="text-xs font-medium text-zinc-300">套用的推流金鑰</span>
                <button
                  type="button"
                  onclick={() => openBindingModal(relay)}
                  class="inline-flex min-h-[32px] cursor-pointer items-center gap-1.5 rounded-lg border border-white/12 bg-zinc-900 px-2.5 text-xs font-medium text-zinc-200 transition-colors hover:border-white/22 hover:bg-zinc-800 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:min-h-[38px]"
                >
                  <Icon name="link" size={13} />
                  <span>選擇推流金鑰</span>
                </button>
              </div>

              {#if boundIds.length === 0}
                <div class="text-xs text-zinc-400">
                  <span>尚未套用任何推流金鑰</span>
                  <span class="text-zinc-500"> · 可選擇要套用的推流金鑰</span>
                </div>
              {:else if keysLoading && keys.length === 0}
                <p class="text-xs text-zinc-500">載入金鑰資訊中…</p>
              {:else}
                <div class="flex flex-wrap gap-2">
                  {#each visibleKeys as k (k.id)}
                    {const kLive = $derived(isKeyLive(k))}
                    <span
                      class={`inline-flex max-w-full flex-wrap items-center gap-1.5 rounded-lg border px-2.5 py-1 text-xs ${
                        kLive
                          ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-100'
                          : 'border-white/10 bg-zinc-900/90 text-zinc-200'
                      }`}
                    >
                      {#if kLive}
                        <span class="inline-flex items-center gap-1 text-[10px] font-semibold text-emerald-300">
                          <span class="h-1.5 w-1.5 rounded-full bg-emerald-400" aria-hidden="true"></span>
                          <span>直播中</span>
                        </span>
                      {/if}
                      <span class="truncate font-medium">{formatKeyLabel(k)}</span>
                      <span class="font-mono-num text-[10px] text-zinc-400">
                        {k.app_name}{#if authStore.isAdmin} · {k.username}{/if}
                      </span>
                    </span>
                  {/each}

                  {#if hiddenCount > 0}
                    <span
                      title="另有其他使用者擁有的推流金鑰已套用此目標（你無權檢視）"
                      class="inline-flex items-center rounded-lg border border-white/10 bg-zinc-800/70 px-2.5 py-1 text-xs text-zinc-300"
                    >
                      <span>+{hiddenCount} 把其他金鑰</span>
                      <span class="sr-only">（由其他使用者擁有，無法檢視詳情）</span>
                    </span>
                  {/if}
                </div>
              {/if}
            </div>

            <!-- Live Telemetry -->
            {#if showTelemetry}
              <div class="flex flex-col gap-2.5 rounded-xl border border-white/6 bg-zinc-950/60 px-3 py-2.5 sm:flex-row sm:items-center sm:justify-between">
                <div class="grid min-w-0 flex-1 grid-cols-2 gap-x-4 gap-y-2 text-[11px] sm:grid-cols-4">
                  <div>
                    <div class="text-zinc-400">出站碼率</div>
                    <div class="font-mono-num mt-0.5 font-medium text-purple-300">
                      {formatBitrate(relay.bitrate_kbps)}
                    </div>
                  </div>
                  <div>
                    <div class="text-zinc-400">丟包</div>
                    <div
                      class={`font-mono-num mt-0.5 font-medium ${
                        relay.dropped_frames > 0 ? 'text-amber-300' : 'text-zinc-200'
                      }`}
                    >
                      {relay.dropped_frames}
                    </div>
                  </div>
                  <div>
                    <div class="text-zinc-400">重連</div>
                    <div class="font-mono-num mt-0.5 font-medium text-zinc-200">
                      {relay.reconnect_count}
                    </div>
                  </div>
                  <div>
                    <div class="text-zinc-400">已傳送</div>
                    <div class="font-mono-num mt-0.5 font-medium text-zinc-200">
                      {formatBytes(relay.bytes_sent)}
                    </div>
                  </div>
                </div>

                {#if canManage && hasVisibleLive && relay.stream_secret !== '' && relay.state !== 'awaiting_secret'}
                  <button
                    type="button"
                    disabled={restarting || !relay.is_enabled}
                    onclick={() => handleRestartRelay(relay)}
                    class="inline-flex min-h-[34px] shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-lg border border-white/10 bg-zinc-800 px-3 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-45 max-sm:min-h-[40px] max-sm:w-full"
                  >
                    <Icon name={restarting ? 'spinner' : 'refresh'} size={13} />
                    <span>強制重連</span>
                  </button>
                {/if}
              </div>
            {/if}

            <!-- Last Error -->
            {#if relay.last_error}
              <div
                title={relay.last_error}
                class="flex items-start gap-1.5 rounded-lg border border-rose-500/25 bg-rose-500/10 px-3 py-2 text-xs text-rose-300"
              >
                <Icon name="alert" size={14} class="mt-0.5 shrink-0 text-rose-400" />
                <div class="min-w-0 flex-1">
                  {#if errorHint}
                    <p class="break-words font-medium leading-snug">{errorHint}</p>
                    <p class="mt-1 break-words font-mono text-[11px] leading-snug text-rose-300/70">
                      {relay.last_error}
                    </p>
                  {:else}
                    <span class="block break-words">{relay.last_error}</span>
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
                  <span>編輯</span>
                </button>
                <button
                  type="button"
                  onclick={() => (deleteRelayTarget = relay)}
                  class="inline-flex min-h-[34px] cursor-pointer items-center gap-1 rounded-lg px-2.5 text-xs font-medium text-rose-300 transition-colors hover:bg-rose-500/12 hover:text-rose-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400/70 max-sm:min-h-[40px]"
                >
                  <Icon name="trash" size={13} />
                  <span>刪除</span>
                </button>
              </div>
            {/if}
          </Card>
        {/each}
      </div>
    {/if}
  </section>

  <!-- Section 2: Stream Keys (secondary, below relay targets) -->
  <section aria-label="推流金鑰清單" class="space-y-4 border-t border-white/8 pt-7">
    <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
      <div class="min-w-0">
        <h2 class="text-base font-semibold tracking-tight text-zinc-100">
          推流金鑰
          <span class="font-mono-num ml-1 text-sm font-normal text-zinc-400">({keys.length})</span>
        </h2>
        <p class="mt-1 flex items-start gap-1.5 text-xs leading-relaxed text-zinc-400">
          <Icon name="info" size={13} class="mt-0.5 shrink-0 text-sky-400" />
          <span>
            OBS 建議設定：<span class="font-mono-num text-zinc-300">1080p 60fps、6000 kbps、GOP 2s、AAC 128–160 kbps</span>，原畫直通不轉碼。
          </span>
        </p>
      </div>

      <div class="flex shrink-0 flex-wrap items-center gap-2">
        <button
          type="button"
          onclick={loadKeys}
          disabled={keysLoading}
          class="inline-flex min-h-[38px] cursor-pointer items-center gap-1.5 rounded-xl px-2.5 text-xs font-medium text-zinc-400 transition-colors hover:bg-white/6 hover:text-zinc-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50 max-sm:min-h-[40px]"
        >
          <Icon name={keysLoading ? 'spinner' : 'refresh'} size={13} />
          <span>更新</span>
        </button>
        <button
          type="button"
          onclick={openCreateKeyModal}
          class="inline-flex min-h-[38px] shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/12 bg-zinc-900 px-3.5 text-xs font-medium text-zinc-200 transition-colors hover:border-white/22 hover:bg-zinc-800 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:min-h-[40px]"
        >
          <Icon name="plus" size={15} />
          <span>新增推流金鑰</span>
        </button>
      </div>
    </div>

    {#if noIngestListener}
      <div
        role="alert"
        class="flex items-start gap-2 rounded-xl border border-amber-500/30 bg-amber-500/10 px-4 py-3 text-xs leading-relaxed text-amber-200"
      >
        <Icon name="alert" size={15} class="mt-0.5 shrink-0 text-amber-400" />
        <span>伺服器目前未啟用 RTMP 或 RTMPS 接收入口，請聯絡系統管理員檢查設定。</span>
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
          <span>重試</span>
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
          onclick={loadKeys}
          class="inline-flex min-h-[36px] shrink-0 cursor-pointer items-center gap-1.5 rounded-xl border border-rose-400/30 bg-rose-500/15 px-3 text-xs font-medium text-rose-100 transition-colors hover:bg-rose-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400"
        >
          <Icon name="refresh" size={14} />
          <span>重試</span>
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
        <h3 class="text-sm font-semibold text-zinc-100">尚未建立推流金鑰</h3>
        <p class="mt-1.5 max-w-md text-xs leading-relaxed text-zinc-400">
          建立後即可在 OBS 填入伺服器位址與推流金鑰；既有的轉推目標可再套用到新金鑰。
        </p>
        <button
          type="button"
          onclick={openCreateKeyModal}
          class="mt-5 inline-flex min-h-[38px] cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/12 bg-zinc-900 px-4 text-xs font-medium text-zinc-200 transition-colors hover:border-white/22 hover:bg-zinc-800 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:min-h-[40px] max-sm:w-full"
        >
          <Icon name="plus" size={14} />
          <span>新增推流金鑰</span>
        </button>
      </div>
    {:else if keys.length > 0}
      <div class="grid grid-cols-1 gap-4 lg:grid-cols-2">
        {#each keys as item (item.id)}
          {const isLive = $derived(isKeyLive(item))}
          {const revealed = $derived(Boolean(revealedKeyIds[item.id]))}
          {const toggling = $derived(Boolean(keyTogglePendingIds[item.id]))}
          {const obsServer = $derived(getPreferredObsServer(item.app_name))}
          {const appliedRelays = $derived(relaysByKeyId.get(item.id) ?? [])}

          <Card padding="p-5" class="flex min-w-0 flex-col gap-3.5">
            <!-- Header -->
            <div class="flex items-start justify-between gap-3">
              <div class="min-w-0 flex-1">
                <div class="flex flex-wrap items-center gap-2">
                  <h3 class="truncate text-sm font-semibold text-zinc-50">
                    {formatKeyLabel(item)}
                  </h3>
                  {#if isLive}
                    <span class="inline-flex shrink-0 items-center gap-1 rounded-full border border-emerald-500/35 bg-emerald-500/12 px-2 py-0.5 text-[10px] font-semibold whitespace-nowrap text-emerald-300">
                      <span class="h-1.5 w-1.5 rounded-full bg-emerald-400" aria-hidden="true"></span>
                      <span>直播中</span>
                    </span>
                  {/if}
                </div>
                <div class="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-zinc-400">
                  <span class="font-mono-num text-zinc-300">app: {item.app_name}</span>
                  {#if authStore.isAdmin}
                    <span class="text-zinc-600">·</span>
                    <span>擁有者 {item.username}</span>
                  {/if}
                </div>
              </div>

              <Toggle
                size="sm"
                checked={item.is_enabled}
                loading={toggling}
                label={`啟用或停用金鑰「${formatKeyLabel(item)}」`}
                onchange={(next) => requestToggleKey(item, next)}
              />
            </div>

            <!-- OBS Ingest Server -->
            <div class="flex flex-col gap-2 rounded-xl border border-white/8 bg-zinc-950/65 px-3 py-2.5 sm:flex-row sm:items-center sm:justify-between">
              <div class="min-w-0 flex-1">
                <div class="flex flex-wrap items-center gap-1.5 text-[11px] font-medium text-zinc-400">
                  <span>OBS 推流伺服器</span>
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
                  <div class="mt-1 text-xs text-zinc-500">讀取中…</div>
                {:else if serverInfoError && !serverInfo}
                  <div class="mt-1 text-xs text-rose-300">讀取失敗</div>
                {:else}
                  <div class="mt-1 text-xs text-amber-300">未啟用</div>
                {/if}
              </div>

              {#if obsServer}
                <CopyButton
                  value={obsServer.url}
                  label="複製"
                  variant="subtle"
                  class="shrink-0 max-sm:w-full"
                />
              {/if}
            </div>

            <!-- Stream Key Row -->
            <div class="flex items-center gap-1.5 rounded-xl border border-white/8 bg-zinc-950/65 px-3 py-2">
              <span class="shrink-0 text-[11px] font-medium text-zinc-400">推流金鑰</span>
              <span class="font-mono-num min-w-0 flex-1 break-all text-xs text-zinc-200">
                {revealed ? item.stream_key : maskSecret(item.stream_key)}
              </span>
              <button
                type="button"
                onclick={() => toggleRevealKeySecret(item.id)}
                aria-label={revealed ? '隱藏推流金鑰' : '顯示推流金鑰'}
                aria-pressed={revealed}
                title={revealed ? '隱藏金鑰' : '顯示金鑰'}
                class="inline-flex h-7 w-7 shrink-0 cursor-pointer items-center justify-center rounded-lg text-zinc-400 transition-colors hover:bg-white/8 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:h-9 max-sm:w-9"
              >
                <Icon name={revealed ? 'eye-off' : 'eye'} size={14} />
              </button>
              <CopyButton
                value={item.stream_key}
                label="複製推流金鑰"
                compact
                class="h-7! min-h-[28px]! w-7! min-w-[28px]! p-0! max-sm:h-9! max-sm:w-9!"
              />
            </div>

            {#if revealed}
              <p class="-mt-1.5 px-1 text-[11px] text-amber-300/90">
                已顯示完整推流金鑰，將於 30 秒後自動隱藏。
              </p>
            {/if}

            <!-- Applied Relay Targets (read-only chips) -->
            <div class="space-y-1.5">
              <div class="text-[11px] font-medium text-zinc-400">套用的轉推目標</div>
              {#if appliedRelays.length === 0}
                <p class="text-xs text-zinc-500">尚未套用轉推目標</p>
              {:else}
                <div class="flex flex-wrap gap-1.5">
                  {#each appliedRelays as r (r.id)}
                    {const keyRelayState = $derived(relayStateForKey(item.id, r, isLive))}
                    {const stateMeta = $derived(RELAY_STATE_META[keyRelayState] ?? RELAY_STATE_META.offline)}
                    <span
                      class="inline-flex max-w-full items-center gap-1.5 rounded-lg border border-white/10 bg-zinc-900/90 px-2 py-1 text-xs text-zinc-200"
                    >
                      <PlatformIcon platform={r.platform} size={13} colored />
                      <span class="truncate">{r.name}</span>
                      <span
                        class={`h-1.5 w-1.5 shrink-0 rounded-full ${stateMeta.dotClass}`}
                        aria-hidden="true"
                      ></span>
                      <span class="sr-only">（{stateMeta.label}）</span>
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
                aria-label={`編輯「${formatKeyLabel(item)}」`}
                class="inline-flex min-h-[32px] cursor-pointer items-center gap-1 rounded-lg px-2.5 font-medium text-zinc-300 transition-colors hover:bg-white/8 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:min-h-[38px]"
              >
                <Icon name="edit" size={13} />
                <span>編輯</span>
              </button>
              <button
                type="button"
                onclick={() => (deleteKeyTarget = item)}
                aria-label={`刪除「${formatKeyLabel(item)}」`}
                class="inline-flex min-h-[32px] cursor-pointer items-center gap-1 rounded-lg px-2.5 font-medium text-rose-300 transition-colors hover:bg-rose-500/12 hover:text-rose-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400/70 max-sm:min-h-[38px]"
              >
                <Icon name="trash" size={13} />
                <span>刪除</span>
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
  title={editingRelay ? '編輯轉推目標' : '新增轉推目標'}
  description={editingRelay
    ? '支援 rtmp:// 與 rtmps:// 位址；修改後會即時套用到所有已套用此目標的推流金鑰。'
    : '建立一次轉推目標，並可立即選擇要套用至哪些推流金鑰。'}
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
          此轉推目標目前套用至 {boundKeyIds(editingRelay).length} 把推流金鑰（{formatBoundKeysSummary(editingRelay)}），變更會同時套用到這些金鑰。
        </span>
      </div>
    {/if}

    <!-- Platform presets -->
    <div class="space-y-2">
      <span class="block text-sm font-medium text-zinc-200">平台預設</span>
      <div class="grid grid-cols-2 gap-2 sm:grid-cols-3 lg:grid-cols-6" role="group" aria-label="選擇轉推平台">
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
            <span class="min-w-0 truncate text-xs font-medium">{preset.label}</span>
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
      <label for="relay-name" class="block text-sm font-medium text-zinc-200">目標名稱</label>
      <input
        id="relay-name"
        type="text"
        data-autofocus
        bind:value={relayName}
        oninput={() => (relayNameTouched = true)}
        placeholder="例如：YouTube 主頻道"
        class="block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
      />
    </div>

    <div class="space-y-1.5">
      <label for="relay-url" class="block text-sm font-medium text-zinc-200">
        RTMP(S) 伺服器位址
      </label>
      <input
        id="relay-url"
        type="url"
        autocomplete="off"
        spellcheck="false"
        bind:value={relayUrl}
        oninput={() => (relayUrlError = null)}
        placeholder="rtmp://a.rtmp.youtube.com/live2 或 rtmps://..."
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
        推流碼（Stream Secret）
        {#if relayOneTime}
          <span class="ml-1 text-xs font-normal text-sky-300">（選填）</span>
        {:else if editingOneTimeWithoutSecret}
          <span class="ml-1 text-xs font-normal text-amber-300">（必填）</span>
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
                ? '目前尚未設定，可留空稍後再輸入'
                : '關閉一次性串流前請輸入推流碼'
              : '留空表示不變更'
            : relayOneTime
              ? '可留空，開播前再輸入本次串流碼'
              : '貼上平台提供的推流金鑰 / 串流碼'}
          class="font-mono-num block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 pr-11 pl-3.5 text-sm text-zinc-100 placeholder:font-sans placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
        />
        <button
          type="button"
          onclick={() => (relayShowSecret = !relayShowSecret)}
          aria-label={relayShowSecret ? '隱藏推流碼' : '顯示推流碼'}
          aria-pressed={relayShowSecret}
          class="absolute inset-y-0 right-0 flex w-11 cursor-pointer items-center justify-center rounded-r-xl text-zinc-400 transition-colors hover:text-zinc-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/60"
        >
          <Icon name={relayShowSecret ? 'eye-off' : 'eye'} size={16} />
        </button>
      </div>
    </div>

    <div class="flex items-start justify-between gap-4 rounded-xl border border-white/8 bg-zinc-900/60 px-4 py-3">
      <div class="min-w-0">
        <div class="text-sm font-medium text-zinc-200">一次性串流</div>
        <div class="mt-0.5 text-xs leading-relaxed text-zinc-400">
          適合每次開播都會產生新串流碼的平台（例如 Facebook）。所有套用的金鑰結束直播後會自動清除本次串流碼。
        </div>
      </div>
      <div class="pt-0.5">
        <Toggle
          checked={relayOneTime}
          label="一次性串流"
          onchange={(next) => {
            relayOneTime = next;
            relayOneTimeTouched = true;
          }}
        />
      </div>
    </div>

    <div class="flex items-center justify-between gap-4 rounded-xl border border-white/8 bg-zinc-900/60 px-4 py-3">
      <div>
        <div class="text-sm font-medium text-zinc-200">啟用此轉推目標</div>
        <div class="text-xs text-zinc-400">直播中切換可即時啟停轉推，不中斷來源推流。</div>
      </div>
      <Toggle
        checked={relayEnabled}
        label="啟用轉推目標"
        onchange={(next) => (relayEnabled = next)}
      />
    </div>

    <!-- Create-only: owner selector (admin) & applied stream keys checkboxes -->
    {#if !editingRelay}
      {#if authStore.isAdmin && users.length > 0}
        <div class="space-y-1.5">
          <label for="relay-owner" class="block text-sm font-medium text-zinc-200">擁有者</label>
          <select
            id="relay-owner"
            bind:value={relayOwnerId}
            class="block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
          >
            {#each users as u (u.id)}
              <option value={String(u.id)}>
                {u.username}（{u.role === 'admin' ? '管理員' : '使用者'}）
              </option>
            {/each}
          </select>
        </div>
      {/if}

      <div class="space-y-2 rounded-xl border border-white/8 bg-zinc-900/50 p-4">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <span class="text-sm font-medium text-zinc-200">套用的推流金鑰</span>
          {#if keys.length > 1}
            <span class="text-xs text-zinc-400">可先不選，建立後再套用到推流金鑰</span>
          {/if}
        </div>

        {#if keys.length === 0}
          <p class="text-xs leading-relaxed text-zinc-400">
            尚未建立推流金鑰。你可以先建立這個轉推目標，之後再建立金鑰並套用。
          </p>
        {:else}
          <div class="max-h-52 space-y-1.5 overflow-y-auto pr-0.5">
            {#each keys as k (k.id)}
              {const checked = $derived(relayCreateKeyIds.includes(k.id))}
              {const kLive = $derived(isKeyLive(k))}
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
                      <span class="inline-flex shrink-0 items-center gap-1 rounded-full border border-emerald-500/35 bg-emerald-500/12 px-1.5 py-0 text-[10px] font-semibold text-emerald-300">
                        <span class="h-1.5 w-1.5 rounded-full bg-emerald-400" aria-hidden="true"></span>
                        <span>直播中</span>
                      </span>
                    {/if}
                  </div>
                  <div class="mt-0.5 flex flex-wrap items-center gap-x-2 text-[11px] text-zinc-400">
                    <span class="font-mono-num">app: {k.app_name}</span>
                    {#if authStore.isAdmin}
                      <span class="text-zinc-600">·</span>
                      <span>擁有者 {k.username}</span>
                    {/if}
                  </div>
                </div>
              </label>
            {/each}
          </div>

          {#if createRelayHasLiveSelection}
            <p class="text-[11px] text-emerald-300/90">
              已勾選的直播中金鑰會在建立後立即啟動轉推。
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
      取消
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
      <span>{editingRelay ? '儲存變更' : '新增目標'}</span>
    </button>
  {/snippet}
</Modal>

<!-- Select Stream Keys Modal (per relay target) -->
<Modal
  open={bindingTargetRelay !== null}
  title="選擇推流金鑰"
  description={bindingTargetRelay
    ? `選擇要套用「${bindingTargetRelay.name}」的推流金鑰。同一個目標的設定與串流碼會由所有勾選的金鑰共用。`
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
          <span>正在載入最新的轉推目標與推流金鑰…</span>
        </div>
      {:else}
        {#if !bindingTargetCanManage}
          <div
            class="flex items-start gap-2 rounded-xl border border-sky-500/25 bg-sky-500/10 px-3.5 py-2.5 text-xs leading-relaxed text-sky-200"
          >
            <Icon name="info" size={15} class="mt-0.5 shrink-0 text-sky-400" />
            <span>只有目標擁有者可以新增套用的金鑰；你可以取消勾選，將自己的金鑰從此目標移除。</span>
          </div>
        {:else if !authStore.isAdmin && bindingHiddenKeyCount > 0}
          <div
            class="flex items-start gap-2 rounded-xl border border-white/10 bg-zinc-900/70 px-3.5 py-2.5 text-xs leading-relaxed text-zinc-300"
          >
            <Icon name="info" size={15} class="mt-0.5 shrink-0 text-zinc-400" />
            <span>另有 {bindingHiddenKeyCount} 把由其他使用者擁有的金鑰套用此目標，儲存時會保留那些設定。</span>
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
          <p class="text-sm font-medium text-zinc-100">尚未建立推流金鑰</p>
          <p class="mt-1 text-xs text-zinc-400">建立金鑰後即可套用至此轉推目標。</p>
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
            <span>新增推流金鑰</span>
          </button>
        </div>
      {:else if bindingCandidateKeys.length === 0}
        <p class="rounded-xl border border-white/8 bg-zinc-900/60 px-4 py-5 text-center text-xs text-zinc-400">
          目前沒有可調整的推流金鑰。
        </p>
      {:else}
        <div class="max-h-72 space-y-2 overflow-y-auto pr-0.5">
          {#each bindingCandidateKeys as k (k.id)}
            {const checked = $derived(bindingSelectedKeyIds.includes(k.id))}
            {const kLive = $derived(isKeyLive(k))}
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
                    <span class="inline-flex shrink-0 items-center gap-1 rounded-full border border-emerald-500/35 bg-emerald-500/12 px-2 py-0.5 text-[10px] font-semibold text-emerald-300">
                      <span class="h-1.5 w-1.5 rounded-full bg-emerald-400" aria-hidden="true"></span>
                      <span>直播中</span>
                    </span>
                  {/if}
                </div>
                <div class="mt-0.5 flex flex-wrap items-center gap-x-2 text-xs text-zinc-400">
                  <span class="font-mono-num">app: {k.app_name}</span>
                  {#if authStore.isAdmin}
                    <span class="text-zinc-600">·</span>
                    <span>擁有者 {k.username}</span>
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
            取消勾選的直播中金鑰（{bindingRemovedLiveKeys.map((k) => formatKeyLabel(k)).join('、')}）在儲存後會立即停止此目標的轉推輸出。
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
      取消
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
        <span>套用變更</span>
      </button>
    {/if}
  {/snippet}
</Modal>

<!-- Set One-Time Relay Secret Modal -->
<Modal
  open={secretModalRelay !== null}
  title="設定本次串流碼"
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
          此轉推目標目前停用；儲存後需先啟用它才會開始轉推。一次性目標：只要仍有套用的金鑰正在直播，本場串流碼會保留到最後一把直播中的金鑰結束才清除；若在直播中改成新串流碼，新碼會保留給下一場。
        {:else if secretModalHasAnyLive}
          儲存後會立即套用到所有已勾選的推流金鑰；正在直播的金鑰（{liveBoundKeysLabel(secretModalLiveBoundIds)}）會以新串流碼重新連線或啟動轉推。一次性目標：只要仍有套用的金鑰正在直播，本場串流碼會保留到最後一把直播中的金鑰結束才清除；若在直播中改成新串流碼，新碼會保留給下一場。
        {:else}
          一次性目標：只要仍有套用的金鑰正在直播，本場串流碼會保留到最後一把直播中的金鑰結束才清除；若在直播中改成新串流碼，新碼會保留給下一場。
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
          本次串流碼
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
            placeholder="貼上本次開播產生的串流碼"
            class="font-mono-num block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 pr-11 pl-3.5 text-sm text-zinc-100 placeholder:font-sans placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
          />
          <button
            type="button"
            onclick={() => (secretModalShow = !secretModalShow)}
            aria-label={secretModalShow ? '隱藏串流碼' : '顯示串流碼'}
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
      取消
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
      <span>儲存串流碼</span>
    </button>
  {/snippet}
</Modal>

<!-- Create / Edit Stream Key Modal -->
<Modal
  open={keyModalOpen}
  title={editingKey ? '編輯推流金鑰' : '新增推流金鑰'}
  description={editingKey
    ? '更新 App 名稱、標題或推流金鑰。變更推流金鑰、App 名稱或停用正在直播的金鑰，系統將中斷推流，OBS 需改用新的金鑰與 App 名稱重新連線。'
    : '推流金鑰留空時，伺服器將自動產生安全隨機金鑰。'}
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
          此金鑰目前正在直播中。儲存後將立即中斷目前的推流，OBS 需改用新的推流金鑰與 App 名稱重新連線。
        </span>
      </div>
    {/if}

    <div class="space-y-1.5">
      <label for="sk-title" class="block text-sm font-medium text-zinc-200">名稱 / 標題</label>
      <input
        id="sk-title"
        type="text"
        bind:value={keyTitle}
        placeholder="例如：主頻道直播"
        data-autofocus
        class="block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
      />
    </div>

    <div class="space-y-1.5">
      <label for="sk-app" class="block text-sm font-medium text-zinc-200">App 名稱</label>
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
        {editingKey ? '推流金鑰' : '自訂推流金鑰（選填）'}
      </label>
      {#if editingKey}
        <div class="flex flex-wrap items-center gap-2">
          <input
            id="sk-secret"
            type="text"
            autocomplete="off"
            spellcheck="false"
            bind:value={keyCustomSecret}
            placeholder="輸入推流金鑰"
            class="font-mono-num block min-h-[42px] min-w-0 flex-1 rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
          />
          <button
            type="button"
            onclick={handleRegenerateKey}
            class="inline-flex min-h-[42px] shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/12 bg-zinc-900 px-3 text-xs font-medium whitespace-nowrap text-zinc-200 transition-colors hover:border-white/22 hover:bg-zinc-800 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
          >
            <Icon name="refresh" size={14} />
            <span>重新生成</span>
          </button>
        </div>
        <p class="text-xs leading-relaxed text-zinc-400">
          「重新生成」會產生新的 <span class="font-mono-num text-zinc-300">sk_</span> 隨機金鑰；需按「儲存變更」才會生效。
        </p>
      {:else}
        <input
          id="sk-secret"
          type="text"
          autocomplete="off"
          spellcheck="false"
          bind:value={keyCustomSecret}
          placeholder="留空由系統自動產生"
          class="font-mono-num block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
        />
      {/if}
    </div>

    {#if authStore.isAdmin && !editingKey && users.length > 0}
      <div class="space-y-1.5">
        <label for="sk-owner" class="block text-sm font-medium text-zinc-200">擁有者帳號</label>
        <select
          id="sk-owner"
          bind:value={keyOwnerId}
          class="block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 px-3.5 text-sm text-zinc-100 focus:border-emerald-400/60 focus:outline-none focus:ring-2 focus:ring-emerald-400/25"
        >
          {#each users as u (u.id)}
            <option value={String(u.id)}>
              {u.username}（{u.role === 'admin' ? '管理員' : '使用者'}）
            </option>
          {/each}
        </select>
      </div>
    {/if}

    <div class="flex items-center justify-between rounded-xl border border-white/8 bg-zinc-900/60 px-4 py-3">
      <div>
        <div class="text-sm font-medium text-zinc-200">啟用此推流金鑰</div>
        <div class="text-xs text-zinc-400">關閉後將禁止此金鑰推流。</div>
      </div>
      <Toggle
        checked={keyEnabled}
        label="啟用推流金鑰"
        onchange={(next) => (keyEnabled = next)}
      />
    </div>
  </form>

  {#snippet footer()}
    <button
      type="button"
      disabled={keySubmitting}
      onclick={() => (keyModalOpen = false)}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50"
    >
      取消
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
      <span>{editingKey ? '儲存變更' : '建立金鑰'}</span>
    </button>
  {/snippet}
</Modal>

<!-- Confirm Remove Live Keys from Relay Target -->
<ConfirmDialog
  open={bindingConfirmRemoveLive}
  title="確認移除直播中的金鑰"
  message={bindingTargetRelay
    ? `取消勾選的金鑰（${bindingRemovedLiveKeys.map((k) => formatKeyLabel(k)).join('、')}）目前正在直播中。套用變更後將立即停止這些金鑰對「${bindingTargetRelay.name}」的轉推輸出，確定要繼續嗎？`
    : ''}
  confirmLabel="停止並套用變更"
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
  title="確認刪除轉推目標"
  message={deleteRelayTarget
    ? boundKeyIds(deleteRelayTarget).length > 0
      ? `確定要刪除轉推目標「${deleteRelayTarget.name}」嗎？此目標目前套用於 ${boundKeyIds(deleteRelayTarget).length} 把推流金鑰（${formatBoundKeysSummary(deleteRelayTarget)}）；刪除後會立即停止所有直播中的轉推輸出，且無法復原。`
      : `確定要刪除轉推目標「${deleteRelayTarget.name}」嗎？刪除後會立即停止所有直播中的轉推輸出，且無法復原。`
    : ''}
  confirmLabel="確認刪除"
  busy={deletingRelay}
  onconfirm={confirmDeleteRelay}
  oncancel={() => {
    if (!deletingRelay) deleteRelayTarget = null;
  }}
/>

<!-- Delete Stream Key Confirm -->
<ConfirmDialog
  open={deleteKeyTarget !== null}
  title="確認刪除推流金鑰"
  message={deleteKeyTarget
    ? `確定要刪除「${formatKeyLabel(deleteKeyTarget)}」嗎？此操作會立即中斷正在進行的推流，並從所有轉推目標移除這把金鑰；轉推目標本身會保留。`
    : ''}
  confirmLabel="確認刪除"
  busy={deletingKey}
  onconfirm={confirmDeleteKey}
  oncancel={() => {
    if (!deletingKey) deleteKeyTarget = null;
  }}
/>

<!-- Disable Live Stream Key Confirm -->
<ConfirmDialog
  open={disableKeyTarget !== null}
  title="確認停用直播中的金鑰"
  message={disableKeyTarget
    ? `「${formatKeyLabel(disableKeyTarget)}」目前正在直播中。停用後將立即踢出推流並中斷所有轉推，確定要繼續嗎？`
    : ''}
  confirmLabel="停用並中斷"
  tone="warning"
  busy={disableKeyTarget ? Boolean(keyTogglePendingIds[disableKeyTarget.id]) : false}
  onconfirm={() => {
    if (disableKeyTarget) executeToggleKey(disableKeyTarget, false);
  }}
  oncancel={() => (disableKeyTarget = null)}
/>
