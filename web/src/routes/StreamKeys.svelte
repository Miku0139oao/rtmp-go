<script lang="ts">
  import { onMount } from 'svelte';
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
    type Platform,
    type Relay,
    type ServerInfo,
    type StreamKey,
    type User
  } from '../lib/types';

  // Server info
  let serverInfo = $state<ServerInfo | null>(null);
  let serverInfoLoading = $state(true);
  let serverInfoError = $state<string | null>(null);

  // Keys
  let keys = $state<StreamKey[]>([]);
  let keysLoading = $state(true);
  let keysError = $state<string | null>(null);
  let selectedKeyId = $state<number | null>(null);
  let revealedKeyIds = $state<Record<number, boolean>>({});
  let keyTogglePendingIds = $state<Record<number, boolean>>({});

  // Admin user list for owner selector
  let users = $state<User[]>([]);

  // Relays for selected key
  let relays = $state<Relay[]>([]);
  let relaysLoading = $state(false);
  let relaysError = $state<string | null>(null);

  // Monotonic request counters: a response is only applied when no newer
  // request or local mutation has been issued since it was started, so a slow
  // earlier response can never revert newer state.
  let keysRequestSeq = 0;
  let relaysRequestSeq = 0;

  // Revealed relay secrets (auto-hide after 30s or key switch/unmount)
  let revealedSecrets = $state<Record<number, string>>({});
  let secretLoadingIds = $state<Record<number, boolean>>({});
  const secretTimers = new Map<number, ReturnType<typeof setTimeout>>();

  // Key modal state
  let keyModalOpen = $state(false);
  let editingKey = $state<StreamKey | null>(null);
  let keyAppName = $state('live');
  let keyTitle = $state('');
  let keyCustomSecret = $state('');
  let keyEnabled = $state(true);
  let keyOwnerId = $state<string>('');
  let keyFormError = $state<string | null>(null);
  let keySubmitting = $state(false);

  // Key delete / disable confirm
  let deleteKeyTarget = $state<StreamKey | null>(null);
  let deletingKey = $state(false);
  let disableKeyTarget = $state<StreamKey | null>(null);

  // Relay modal state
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
  let relayFormError = $state<string | null>(null);
  let relayUrlError = $state<string | null>(null);
  let relaySubmitting = $state(false);

  // Compact one-time secret modal state
  let secretModalRelay = $state<Relay | null>(null);
  let secretModalValue = $state('');
  let secretModalShow = $state(false);
  let secretModalError = $state<string | null>(null);
  let secretModalSubmitting = $state(false);

  // Relay delete / unbind confirm
  let deleteRelayTarget = $state<Relay | null>(null);
  let deletingRelay = $state(false);
  let unbindRelayTarget = $state<Relay | null>(null);
  let unbindingRelayIds = $state<Record<number, boolean>>({});

  // Bind shared relay target modal state
  let bindModalOpen = $state(false);
  let libraryRelays = $state<Relay[]>([]);
  let libraryLoading = $state(false);
  let libraryError = $state<string | null>(null);
  let bindActionError = $state<string | null>(null);
  let bindingRelayId = $state<number | null>(null);
  let libraryRequestSeq = 0;

  const selectedKey = $derived(keys.find((k) => k.id === selectedKeyId) ?? null);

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

  const bindableRelays = $derived.by(() => {
    if (!selectedKey) return [];
    return libraryRelays.filter((r) => !boundKeyIds(r).includes(selectedKey.id));
  });

  const displayedLibraryRelays = $derived(selectedKey ? bindableRelays : libraryRelays);

  const editingKeyWillDisconnect = $derived.by(() => {
    if (!editingKey) return false;
    const isLive =
      editingKey.is_enabled && (liveStreamByKeyId.has(editingKey.id) || editingKey.is_live);
    if (!isLive) return false;
    const trimmedSecret = keyCustomSecret.trim();
    const secretChanged = trimmedSecret !== '' && trimmedSecret !== editingKey.stream_key;
    const appChanged = keyAppName.trim() !== editingKey.app_name;
    return secretChanged || appChanged || !keyEnabled;
  });

  // Keep live stream map reactive from WS updates
  const liveStreamByKeyId = $derived.by(() => {
    const map = new Map<number, (typeof streamsStore.items)[number]>();
    for (const s of streamsStore.items) {
      map.set(s.stream_key_id, s);
    }
    return map;
  });

  const selectedLiveStream = $derived(
    selectedKey ? liveStreamByKeyId.get(selectedKey.id) ?? null : null
  );

  const secretModalOtherLiveIds = $derived(
    secretModalRelay ? otherLiveBoundKeyIds(secretModalRelay) : []
  );

  const secretModalHasAnyLive = $derived(
    Boolean(secretModalRelay && (selectedLiveStream !== null || secretModalOtherLiveIds.length > 0))
  );

  // Merge live WS relay runtime stats into displayed relay list. Only runtime
  // fields come from the (possibly one tick older) WS snapshot; config fields
  // always come from the freshly fetched REST row.
  const displayRelays = $derived.by(() => {
    const live = selectedLiveStream;
    if (!live) return relays;
    const liveMap = new Map<number, Relay>();
    for (const r of live.relays) {
      liveMap.set(r.id, r);
    }
    return relays.map((r) => {
      const runtime = liveMap.get(r.id);
      if (!runtime) return r;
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
    });
  });

  const editingOneTimeWithoutSecret = $derived(
    Boolean(editingRelay && editingRelay.is_one_time && editingRelay.stream_secret === '')
  );

  const relaySecretRequired = $derived(
    (!editingRelay && !relayOneTime) || (editingOneTimeWithoutSecret && !relayOneTime)
  );

  const obsUrls = $derived.by(() => {
    if (!serverInfo) return null;
    return buildServerUrls(serverInfo, selectedKey?.app_name || 'live');
  });

  function clearAllRevealedSecrets() {
    for (const timer of secretTimers.values()) {
      clearTimeout(timer);
    }
    secretTimers.clear();
    revealedSecrets = {};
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

  async function toggleRevealSecret(relay: Relay) {
    if (relay.id in revealedSecrets) {
      hideSecret(relay.id);
      return;
    }
    if (relay.stream_secret === '') return;
    secretLoadingIds = { ...secretLoadingIds, [relay.id]: true };
    try {
      const fullSecret = await relaysStore.revealSecret(relay.id);
      if (!fullSecret) {
        // The secret was cleared meanwhile (e.g. the broadcast ended and a
        // one-time secret was consumed): drop the stale reveal and refresh.
        hideSecret(relay.id);
        if (selectedKeyId !== null) await loadRelays(selectedKeyId);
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

  async function loadKeys(preserveSelection = true) {
    const seq = ++keysRequestSeq;
    if (keys.length === 0) keysLoading = true;
    keysError = null;
    try {
      const res = await api.listStreamKeys();
      if (seq !== keysRequestSeq) return;
      keys = Array.isArray(res.stream_keys) ? res.stream_keys : [];
      if (keys.length === 0) {
        selectedKeyId = null;
        relays = [];
      } else if (!preserveSelection || !keys.some((k) => k.id === selectedKeyId)) {
        selectedKeyId = keys[0].id;
      }
    } catch (err) {
      if (seq !== keysRequestSeq) return;
      if (err instanceof ApiError && err.status === 401) return;
      keysError = err instanceof Error ? err.message : '無法載入推流金鑰清單';
    } finally {
      if (seq === keysRequestSeq) {
        keysLoading = false;
      }
    }
  }

  async function loadRelays(keyId: number) {
    const seq = ++relaysRequestSeq;
    relaysLoading = true;
    relaysError = null;
    try {
      const res = await api.listRelays(keyId);
      if (seq !== relaysRequestSeq || selectedKeyId !== keyId) return;
      const nextRelays = Array.isArray(res.relays) ? res.relays : [];
      for (const r of nextRelays) {
        if (r.stream_secret === '') hideSecret(r.id);
      }
      relays = nextRelays;
    } catch (err) {
      if (seq !== relaysRequestSeq) return;
      if (err instanceof ApiError && err.status === 401) return;
      if (selectedKeyId !== keyId) return;
      relaysError = err instanceof Error ? err.message : '無法載入轉推目標清單';
    } finally {
      if (seq === relaysRequestSeq && selectedKeyId === keyId) {
        relaysLoading = false;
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

  onMount(() => {
    // Initial loads must run once: these functions read reactive state (keys,
    // auth, streams) that they also write, which would re-trigger an $effect
    // and hammer the API in a loop.
    loadServerInfo();
    loadKeys(true);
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
    };
  });

  $effect(() => {
    const id = selectedKeyId;
    clearAllRevealedSecrets();
    if (id !== null) {
      loadRelays(id);
    } else {
      relaysRequestSeq += 1;
      relaysLoading = false;
      relaysError = null;
      relays = [];
    }
  });

  // When the selected stream goes offline or is replaced by a new stream
  // (same key), reload its relays so server-side state changes at broadcast
  // end (e.g. a one-time stream's secret being cleared back to
  // awaiting_secret) appear without a manual refresh.
  let lastLiveStreamKeyId: number | null = null;
  let lastLiveStreamId: number | null = null;
  $effect(() => {
    const live = selectedLiveStream;
    const liveKeyId = live?.stream_key_id ?? null;
    const liveId = live?.id ?? null;
    const prevKeyId = lastLiveStreamKeyId;
    const prevId = lastLiveStreamId;
    lastLiveStreamKeyId = liveKeyId;
    lastLiveStreamId = liveId;
    if (
      prevId !== null &&
      liveId !== prevId &&
      selectedKeyId !== null &&
      selectedKeyId === prevKeyId
    ) {
      clearAllRevealedSecrets();
      loadRelays(selectedKeyId);
    }
  });

  // Key actions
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

  function boundKeyIds(relay: Relay): number[] {
    return Array.isArray(relay.bound_stream_key_ids) ? relay.bound_stream_key_ids : [];
  }

  function canManageRelay(relay: Relay): boolean {
    return authStore.isAdmin || relay.user_id === (authStore.user?.id ?? -1);
  }

  function keyLabel(keyId: number): string {
    const k = keyById.get(keyId);
    if (!k) return `金鑰 #${keyId}`;
    return k.title || maskSecret(k.stream_key);
  }

  function boundKeysTitle(ids: number[]): string {
    return ids.map((id) => keyLabel(id)).join('、');
  }

  function otherLiveBoundKeyIds(relay: Relay): number[] {
    const currentKeyId = selectedKey?.id ?? -1;
    return boundKeyIds(relay).filter((id) => id !== currentKeyId && liveStreamByKeyId.has(id));
  }

  function liveBoundKeysTitle(ids: number[]): string {
    return ids
      .map((id) => {
        const live = liveStreamByKeyId.get(id);
        if (live?.title) return live.title;
        return keyLabel(id);
      })
      .join('、');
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
        selectedKeyId = res.stream_key.id;
        toast.success('已建立新的推流金鑰');
      }
      keyModalOpen = false;
      await loadKeys(true);
    } catch (err) {
      keyFormError = err instanceof Error ? err.message : '儲存推流金鑰失敗';
    } finally {
      keySubmitting = false;
    }
  }

  function requestToggleKey(item: StreamKey, nextEnabled: boolean) {
    // A live badge only counts while the key is enabled; disabled keys are
    // kicked by the server and must never look live even if a row is stale.
    const isLive = item.is_enabled && (liveStreamByKeyId.has(item.id) || item.is_live);
    if (!nextEnabled && isLive) {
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
        nextEnabled ? `已啟用推流金鑰「${item.title || maskSecret(item.stream_key)}」` : `已停用推流金鑰「${item.title || maskSecret(item.stream_key)}」`
      );
      if (selectedKeyId === item.id) {
        await loadRelays(item.id);
      }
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
      keys = keys.filter((k) => k.id !== target.id);
      if (selectedKeyId === target.id) {
        selectedKeyId = keys[0]?.id ?? null;
      }
      toast.success(`已刪除推流金鑰「${target.title || maskSecret(target.stream_key)}」`);
      deleteKeyTarget = null;
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '刪除推流金鑰失敗');
    } finally {
      deletingKey = false;
    }
  }

  // Relay actions
  function applyPreset(platform: Platform) {
    relayPlatform = platform;
    relayUrlError = null;
    // Default one-time mode on for Facebook, but never override a choice the
    // user made explicitly with the toggle.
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
    if (!selectedKey) return;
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
    relayFormError = null;
    relayUrlError = null;
    relayModalOpen = true;
  }

  function openEditRelayModal(relay: Relay) {
    editingRelay = relay;
    relayPlatform = relay.platform;
    relayName = relay.name;
    relayUrl = relay.rtmp_url;
    relaySecret = '';
    relayShowSecret = false;
    relayEnabled = relay.is_enabled;
    relayOneTime = relay.is_one_time;
    relayNameTouched = true;
    relayFormError = null;
    relayUrlError = null;
    relayModalOpen = true;
  }

  function openSecretModal(relay: Relay) {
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
    if (!secretModalRelay || !selectedKey) return;
    secretModalError = null;

    const trimmed = secretModalValue.trim();
    if (!trimmed) {
      secretModalError = '請輸入本次串流碼';
      return;
    }

    const target = secretModalRelay;
    const keyId = selectedKey.id;
    secretModalSubmitting = true;
    try {
      const res = await api.updateRelay(target.id, { stream_secret: trimmed });
      relaysRequestSeq += 1;
      relays = relays.map((r) => (r.id === res.relay.id ? { ...r, ...res.relay } : r));
      streamsStore.updateRelay(res.relay);
      hideSecret(target.id);
      const otherLiveBound = boundKeyIds(res.relay).some(
        (id) => id !== keyId && liveStreamByKeyId.has(id)
      );
      toast.success(
        res.relay.is_enabled && (selectedLiveStream !== null || otherLiveBound)
          ? `已設定「${target.name}」本次串流碼，正在啟動/重新連線轉推`
          : `已設定「${target.name}」本次串流碼`
      );
      secretModalRelay = null;
      secretModalValue = '';
      secretModalShow = false;
      await Promise.all([loadRelays(keyId), loadKeys(true)]);
    } catch (err) {
      secretModalError = err instanceof Error ? err.message : '設定串流碼失敗';
    } finally {
      secretModalSubmitting = false;
    }
  }

  async function submitRelayForm(event: SubmitEvent) {
    event.preventDefault();
    if (!editingRelay && !selectedKey) return;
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

    const currentKeyId = selectedKey?.id ?? null;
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
        if (currentKeyId !== null && selectedKeyId === currentKeyId) {
          relays = relays.map((r) => (r.id === res.relay.id ? { ...r, ...res.relay } : r));
        }
        streamsStore.updateRelay(res.relay);
        hideSecret(editingRelay.id);
        toast.success(`已更新轉推目標「${trimmedName}」`);
      } else if (selectedKey) {
        await api.createRelay(selectedKey.id, {
          platform: relayPlatform,
          name: trimmedName,
          rtmp_url: relayUrl.trim(),
          stream_secret: relaySecret.trim(),
          is_enabled: relayEnabled,
          is_one_time: relayOneTime
        });
        toast.success(`已新增轉推目標「${trimmedName}」`);
      }
      relayModalOpen = false;
      await Promise.all([
        currentKeyId !== null && selectedKeyId === currentKeyId
          ? loadRelays(currentKeyId)
          : Promise.resolve(),
        loadKeys(true)
      ]);
    } catch (err) {
      relayFormError = err instanceof Error ? err.message : '儲存轉推目標失敗';
    } finally {
      relaySubmitting = false;
    }
  }

  async function handleToggleRelay(relay: Relay, nextEnabled: boolean) {
    if (!selectedKey) return;
    try {
      const updated = await relaysStore.toggle(relay.id, nextEnabled);
      relaysRequestSeq += 1;
      relays = relays.map((r) => (r.id === updated.id ? { ...r, ...updated } : r));
      toast.success(
        updated.is_enabled ? `已啟用轉推「${relay.name}」` : `已停用轉推「${relay.name}」`
      );
      await Promise.all([loadRelays(selectedKey.id), loadKeys(true)]);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '切換轉推開關失敗');
    }
  }

  async function handleRestartRelay(relay: Relay) {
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

  async function confirmDeleteRelay() {
    if (!deleteRelayTarget) return;
    const target = deleteRelayTarget;
    const keyId = selectedKey?.id ?? null;
    deletingRelay = true;
    try {
      await api.deleteRelay(target.id);
      relaysRequestSeq += 1;
      hideSecret(target.id);
      if (keyId !== null && selectedKeyId === keyId) {
        relays = relays.filter((r) => r.id !== target.id);
      }
      toast.success(`已刪除轉推目標「${target.name}」`);
      deleteRelayTarget = null;
      await Promise.all([
        keyId !== null && selectedKeyId === keyId ? loadRelays(keyId) : Promise.resolve(),
        loadKeys(true)
      ]);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '刪除轉推目標失敗');
    } finally {
      deletingRelay = false;
    }
  }

  function requestUnbindRelay(relay: Relay) {
    if (!selectedKey) return;
    const keyLive =
      selectedLiveStream !== null ||
      Boolean(selectedKey.is_live) ||
      relay.state === 'connected' ||
      relay.state === 'connecting' ||
      relay.state === 'reconnecting';
    const isActivelyRelaying =
      keyLive &&
      relay.is_enabled &&
      relay.stream_secret !== '' &&
      relay.state !== 'awaiting_secret';
    if (isActivelyRelaying) {
      unbindRelayTarget = relay;
      return;
    }
    executeUnbindRelay(selectedKey.id, relay);
  }

  async function executeUnbindRelay(keyId: number, relay: Relay) {
    unbindingRelayIds = { ...unbindingRelayIds, [relay.id]: true };
    try {
      await api.unbindRelay(keyId, relay.id);
      relaysRequestSeq += 1;
      hideSecret(relay.id);
      if (selectedKeyId === keyId) {
        relays = relays.filter((r) => r.id !== relay.id);
      }
      toast.success(`已從此推流金鑰解除綁定「${relay.name}」`);
      unbindRelayTarget = null;
      await Promise.all([
        selectedKeyId === keyId ? loadRelays(keyId) : Promise.resolve(),
        loadKeys(true)
      ]);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '解除綁定失敗');
    } finally {
      const next = { ...unbindingRelayIds };
      delete next[relay.id];
      unbindingRelayIds = next;
    }
  }

  async function loadLibraryRelays() {
    const seq = ++libraryRequestSeq;
    libraryLoading = true;
    libraryError = null;
    try {
      const res = await api.listAllRelays();
      if (seq !== libraryRequestSeq) return;
      libraryRelays = Array.isArray(res.relays) ? res.relays : [];
    } catch (err) {
      if (seq !== libraryRequestSeq) return;
      if (err instanceof ApiError && err.status === 401) return;
      libraryError = err instanceof Error ? err.message : '無法載入共享轉推目標庫';
    } finally {
      if (seq === libraryRequestSeq) {
        libraryLoading = false;
      }
    }
  }

  function openBindRelayModal() {
    bindActionError = null;
    bindingRelayId = null;
    libraryRelays = [];
    bindModalOpen = true;
    loadLibraryRelays();
  }

  function closeBindRelayModal() {
    if (bindingRelayId !== null) return;
    libraryRequestSeq += 1;
    bindModalOpen = false;
    libraryLoading = false;
    libraryError = null;
    bindActionError = null;
  }

  function handleEditFromLibrary(relay: Relay) {
    if (bindingRelayId !== null) return;
    closeBindRelayModal();
    openEditRelayModal(relay);
  }

  function handleDeleteFromLibrary(relay: Relay) {
    if (bindingRelayId !== null) return;
    closeBindRelayModal();
    deleteRelayTarget = relay;
  }

  async function handleBindRelay(relay: Relay) {
    if (!selectedKey || bindingRelayId !== null) return;
    const keyId = selectedKey.id;
    bindingRelayId = relay.id;
    bindActionError = null;
    let shouldReloadLibrary = false;
    try {
      await api.bindRelay(keyId, relay.id);
      libraryRequestSeq += 1;
      bindModalOpen = false;
      bindingRelayId = null;
      toast.success(`已將共享轉推目標「${relay.name}」綁定至此金鑰`);
      await Promise.all([
        selectedKeyId === keyId ? loadRelays(keyId) : Promise.resolve(),
        loadKeys(true)
      ]);
    } catch (err) {
      const msg = err instanceof Error ? err.message : '綁定共享轉推目標失敗';
      bindActionError = msg;
      toast.error(msg);
      if (err instanceof ApiError && err.status === 404) {
        shouldReloadLibrary = true;
      }
    } finally {
      if (bindingRelayId === relay.id) {
        bindingRelayId = null;
      }
    }
    if (shouldReloadLibrary && bindModalOpen) {
      await loadLibraryRelays();
    }
  }
</script>

<div class="space-y-6">
  <!-- Header -->
  <div class="flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between">
    <div>
      <h1 class="text-2xl font-semibold tracking-tight text-zinc-50">推流金鑰與轉推</h1>
      <p class="mt-1 text-sm text-zinc-400">
        管理 OBS 推流設定、來源金鑰，以及可共享並綁定多個金鑰的多平台 RTMP / RTMPS 轉推目標。
      </p>
    </div>

    <div class="flex w-full flex-col gap-2 sm:w-auto sm:flex-row sm:items-center">
      <button
        type="button"
        onclick={openBindRelayModal}
        class="inline-flex min-h-[42px] shrink-0 cursor-pointer items-center justify-center gap-2 rounded-xl border border-white/12 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:border-white/22 hover:bg-zinc-800 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:w-full"
      >
        <Icon name="link" size={16} />
        <span>共享目標庫</span>
      </button>
      <button
        type="button"
        onclick={openCreateKeyModal}
        class="inline-flex min-h-[42px] shrink-0 cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 max-sm:w-full"
      >
        <Icon name="plus" size={17} />
        <span>新增推流金鑰</span>
      </button>
    </div>
  </div>

  <!-- OBS Server Settings Panel -->
  <Card padding="p-5 sm:p-6">
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div class="flex items-center gap-2.5">
        <div
          class="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl border border-white/10 bg-zinc-800/80 text-sky-400"
        >
          <Icon name="server" size={18} />
        </div>
        <div>
          <h2 class="text-base font-semibold tracking-tight text-zinc-50">OBS 推流設定</h2>
          <p class="text-xs text-zinc-400">
            目前顯示 App 名稱：
            <span class="font-mono-num text-zinc-200">{selectedKey?.app_name || 'live'}</span>
          </p>
        </div>
      </div>

      {#if serverInfoError}
        <button
          type="button"
          onclick={loadServerInfo}
          class="inline-flex min-h-[34px] cursor-pointer items-center gap-1.5 rounded-lg border border-rose-500/30 bg-rose-500/10 px-3 text-xs font-medium text-rose-200 transition-colors hover:bg-rose-500/20 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400"
        >
          <Icon name="refresh" size={13} />
          <span>重試讀取</span>
        </button>
      {/if}
    </div>

    {#if serverInfoLoading}
      <div class="mt-4 grid grid-cols-1 gap-3 md:grid-cols-2">
        <div class="h-16 animate-pulse rounded-xl bg-zinc-900"></div>
        <div class="h-16 animate-pulse rounded-xl bg-zinc-900"></div>
      </div>
    {:else if serverInfoError}
      <div
        role="alert"
        class="mt-4 flex items-center gap-2 rounded-xl border border-rose-500/25 bg-rose-500/10 px-4 py-3 text-xs text-rose-200"
      >
        <Icon name="alert" size={15} class="text-rose-400" />
        <span>{serverInfoError}</span>
      </div>
    {:else if serverInfo && obsUrls}
      <div class="mt-4 grid grid-cols-1 gap-3 lg:grid-cols-2">
        {#if obsUrls.rtmp}
          <div class="flex flex-col gap-3 rounded-xl border border-white/8 bg-zinc-950/70 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-center gap-2 text-xs font-medium text-zinc-300">
                <span>明文 RTMP</span>
                <span class="font-mono-num rounded bg-zinc-800 px-1.5 py-0.5 text-[10px] text-zinc-300">
                  TCP {serverInfo.rtmp_port}
                </span>
              </div>
              <div class="font-mono-num mt-1 break-all text-sm text-sky-300">{obsUrls.rtmp}</div>
            </div>
            <CopyButton value={obsUrls.rtmp} label="複製" variant="subtle" class="max-sm:w-full" />
          </div>
        {/if}

        {#if obsUrls.rtmps}
          <div class="flex flex-col gap-3 rounded-xl border border-emerald-500/20 bg-emerald-950/20 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-center gap-2 text-xs font-medium text-emerald-200">
                <Icon name="lock" size={13} class="text-emerald-400" />
                <span>加密 RTMPS</span>
                <span class="font-mono-num rounded border border-emerald-500/25 bg-emerald-500/10 px-1.5 py-0.5 text-[10px] text-emerald-300">
                  連接埠 {serverInfo.rtmps_port}（非 443）
                </span>
              </div>
              <div class="font-mono-num mt-1 break-all text-sm text-emerald-300">
                {obsUrls.rtmps}
              </div>
            </div>
            <CopyButton value={obsUrls.rtmps} label="複製" variant="subtle" class="max-sm:w-full" />
          </div>
        {/if}

        {#if !obsUrls.rtmp && !obsUrls.rtmps}
          <div class="rounded-xl border border-amber-500/25 bg-amber-500/10 px-4 py-3 text-xs text-amber-200 lg:col-span-2">
            伺服器目前未啟用 RTMP 或 RTMPS 接收入口，請聯絡系統管理員檢查設定。
          </div>
        {/if}
      </div>
    {/if}

    <!-- Unified bitrate advice callout -->
    <div
      class="mt-4 flex items-start gap-2.5 rounded-xl border border-sky-500/20 bg-sky-500/8 px-4 py-3 text-xs leading-relaxed text-zinc-200"
    >
      <Icon name="info" size={16} class="mt-0.5 shrink-0 text-sky-400" />
      <p>
        推流端（如 OBS）統一輸出 <span class="font-mono-num font-medium text-white">1080p 60fps、6000 kbps、關鍵影格間隔 GOP 2s、音訊 AAC 128–160 kbps</span>，所有平台原畫直通不轉碼。
      </p>
    </div>
  </Card>

  <!-- Keys & Relays Error -->
  {#if keysError}
    <div
      role="alert"
      class="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-rose-500/30 bg-rose-500/10 px-5 py-4 text-sm text-rose-200"
    >
      <div class="flex items-center gap-2.5">
        <Icon name="alert" size={18} class="text-rose-400" />
        <span>{keysError}</span>
      </div>
      <button
        type="button"
        onclick={() => loadKeys(true)}
        class="inline-flex min-h-[36px] cursor-pointer items-center gap-1.5 rounded-xl border border-rose-400/30 bg-rose-500/15 px-3 text-xs font-medium text-rose-100 transition-colors hover:bg-rose-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400"
      >
        <Icon name="refresh" size={14} />
        <span>重試</span>
      </button>
    </div>
  {/if}

  <!-- Master-Detail Layout -->
  {#if keysLoading && keys.length === 0}
    <div class="grid grid-cols-1 gap-5 lg:grid-cols-[minmax(320px,380px)_1fr]">
      <div class="space-y-3">
        {#each [1, 2, 3] as n (n)}
          <div class="h-28 animate-pulse rounded-2xl bg-zinc-900"></div>
        {/each}
      </div>
      <div class="h-72 animate-pulse rounded-2xl bg-zinc-900"></div>
    </div>
  {:else if keys.length === 0}
    <Card padding="p-10 sm:p-14">
      <div class="flex flex-col items-center justify-center text-center">
        <div
          class="mb-4 flex h-14 w-14 items-center justify-center rounded-2xl border border-white/10 bg-zinc-900 text-zinc-400"
        >
          <Icon name="keys" size={26} />
        </div>
        <h2 class="text-base font-semibold text-zinc-100">尚未建立任何推流金鑰</h2>
        <p class="mt-2 max-w-md text-sm text-zinc-400">
          建立第一組推流金鑰後，即可將其填入 OBS 並為各直播平台配置轉推目標。
        </p>
        <div class="mt-6 flex flex-wrap items-center justify-center gap-2.5 max-sm:w-full max-sm:flex-col">
          <button
            type="button"
            onclick={openBindRelayModal}
            class="inline-flex min-h-[42px] cursor-pointer items-center justify-center gap-2 rounded-xl border border-white/12 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:border-white/22 hover:bg-zinc-800 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:w-full"
          >
            <Icon name="link" size={16} />
            <span>共享目標庫</span>
          </button>
          <button
            type="button"
            onclick={openCreateKeyModal}
            class="inline-flex min-h-[42px] cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 max-sm:w-full"
          >
            <Icon name="plus" size={16} />
            <span>新增推流金鑰</span>
          </button>
        </div>
      </div>
    </Card>
  {:else}
    <div class="grid grid-cols-1 gap-5 lg:grid-cols-[minmax(320px,390px)_1fr] lg:items-start">
      <!-- Left: Stream Key List -->
      <section aria-label="推流金鑰清單" class="min-w-0 space-y-3">
        <div class="flex items-center justify-between px-1">
          <h2 class="text-sm font-semibold text-zinc-200">
            推流金鑰 <span class="font-mono-num text-zinc-400">({keys.length})</span>
          </h2>
          <button
            type="button"
            onclick={() => loadKeys(true)}
            class="inline-flex min-h-[30px] cursor-pointer items-center gap-1 rounded-lg px-2 text-xs text-zinc-400 transition-colors hover:bg-white/6 hover:text-zinc-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
          >
            <Icon name="refresh" size={13} />
            <span>更新</span>
          </button>
        </div>

        <div class="space-y-2.5">
          {#each keys as item (item.id)}
            {const isSelected = $derived(selectedKeyId === item.id)}
            {const isLive = $derived(item.is_enabled && (liveStreamByKeyId.has(item.id) || item.is_live))}
            {const revealed = $derived(Boolean(revealedKeyIds[item.id]))}
            {const toggling = $derived(Boolean(keyTogglePendingIds[item.id]))}

            <div
              class={`rounded-2xl border p-4 transition-colors ${
                isSelected
                  ? 'border-emerald-500/45 bg-zinc-900/95 shadow-[inset_0_1px_0_rgba(16,185,129,0.12)]'
                  : 'border-white/9 bg-zinc-900/55 hover:border-white/18'
              }`}
            >
              <div class="flex items-start justify-between gap-2">
                <button
                  type="button"
                  onclick={() => (selectedKeyId = item.id)}
                  class="min-w-0 flex-1 cursor-pointer text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 rounded-lg"
                >
                  <div class="flex flex-wrap items-center gap-2">
                    <span class="truncate text-sm font-semibold text-zinc-50">
                      {item.title || maskSecret(item.stream_key)}
                    </span>
                    {#if isLive}
                      <span class="inline-flex items-center gap-1 rounded-full border border-emerald-500/35 bg-emerald-500/12 px-2 py-0.5 text-[10px] font-semibold text-emerald-300">
                        <span class="h-1.5 w-1.5 rounded-full bg-emerald-400" aria-hidden="true"></span>
                        LIVE
                      </span>
                    {/if}
                  </div>
                  <div class="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-zinc-400">
                    <span class="font-mono-num text-zinc-300">app: {item.app_name}</span>
                    {#if authStore.isAdmin}
                      <span class="text-zinc-500">·</span>
                      <span>擁有者 {item.username}</span>
                    {/if}
                  </div>
                </button>

                <Toggle
                  size="sm"
                  checked={item.is_enabled}
                  loading={toggling}
                  label={`啟用或停用金鑰「${item.title || maskSecret(item.stream_key)}」`}
                  onchange={(next) => requestToggleKey(item, next)}
                />
              </div>

              <!-- Masked stream key row -->
              <div class="mt-3 flex items-center gap-1 rounded-xl border border-white/8 bg-zinc-950/70 px-2.5 py-1.5">
                <span class="font-mono-num min-w-0 flex-1 truncate text-xs text-zinc-200">
                  {revealed ? item.stream_key : maskSecret(item.stream_key)}
                </span>
                <button
                  type="button"
                  onclick={() =>
                    (revealedKeyIds = { ...revealedKeyIds, [item.id]: !revealedKeyIds[item.id] })}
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

              <!-- Footer counts & actions -->
              <div class="mt-3 flex flex-wrap items-center justify-between gap-2 border-t border-white/6 pt-2.5 text-xs">
                <button
                  type="button"
                  onclick={() => (selectedKeyId = item.id)}
                  class="font-mono-num cursor-pointer rounded px-1 py-0.5 text-zinc-400 transition-colors hover:text-zinc-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
                >
                  轉推 {item.enabled_relay_count} 啟用 / {item.relay_count} 總計
                </button>

                <div class="flex items-center gap-1">
                  <button
                    type="button"
                    onclick={() => openEditKeyModal(item)}
                    aria-label={`編輯「${item.title || maskSecret(item.stream_key)}」`}
                    class="inline-flex min-h-[30px] cursor-pointer items-center gap-1 rounded-lg px-2 text-zinc-300 transition-colors hover:bg-white/8 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:min-h-[36px]"
                  >
                    <Icon name="edit" size={13} />
                    <span>編輯</span>
                  </button>
                  <button
                    type="button"
                    onclick={() => (deleteKeyTarget = item)}
                    aria-label={`刪除「${item.title || maskSecret(item.stream_key)}」`}
                    class="inline-flex min-h-[30px] cursor-pointer items-center gap-1 rounded-lg px-2 text-rose-300 transition-colors hover:bg-rose-500/12 hover:text-rose-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400/70 max-sm:min-h-[36px]"
                  >
                    <Icon name="trash" size={13} />
                    <span>刪除</span>
                  </button>
                </div>
              </div>
            </div>
          {/each}
        </div>
      </section>

      <!-- Right: Relays for Selected Key -->
      <section aria-label="轉推目標清單" class="min-w-0">
        <Card padding="p-0" class="overflow-hidden">
          {#if selectedKey}
            <div class="flex flex-wrap items-center justify-between gap-3 border-b border-white/8 px-5 py-4 sm:px-6">
              <div class="min-w-0">
                <div class="flex flex-wrap items-center gap-2">
                  <h2 class="truncate text-base font-semibold tracking-tight text-zinc-50">
                    {selectedKey.title || maskSecret(selectedKey.stream_key)} 的轉推目標
                  </h2>
                  {#if selectedLiveStream}
                    <span class="inline-flex items-center gap-1 rounded-full border border-emerald-500/35 bg-emerald-500/12 px-2 py-0.5 text-[11px] font-medium text-emerald-300">
                      <span class="h-1.5 w-1.5 rounded-full bg-emerald-400" aria-hidden="true"></span>
                      直播中（可即時熱切換）
                    </span>
                  {/if}
                </div>
                <p class="font-mono-num mt-0.5 text-xs text-zinc-400">
                  {selectedKey.app_name} · {displayRelays.length} 個轉推目標
                </p>
              </div>

              <div class="flex w-full flex-col gap-2 sm:w-auto sm:flex-row sm:flex-wrap sm:items-center">
                <button
                  type="button"
                  onclick={openBindRelayModal}
                  class="inline-flex min-h-[40px] shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/12 bg-zinc-900 px-3.5 text-xs font-medium text-zinc-200 transition-colors hover:border-white/22 hover:bg-zinc-800 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:w-full"
                >
                  <Icon name="link" size={15} />
                  <span>綁定共享目標</span>
                </button>
                <button
                  type="button"
                  onclick={openCreateRelayModal}
                  class="inline-flex min-h-[40px] shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-xl bg-emerald-500 px-3.5 text-xs font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 max-sm:w-full"
                >
                  <Icon name="plus" size={15} />
                  <span>新增轉推目標</span>
                </button>
              </div>
            </div>

            <div class="p-5 sm:p-6">
              {#if relaysError}
                <div
                  role="alert"
                  class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-rose-500/30 bg-rose-500/10 px-4 py-3 text-xs text-rose-200"
                >
                  <span>{relaysError}</span>
                  <button
                    type="button"
                    onclick={() => loadRelays(selectedKey.id)}
                    class="inline-flex min-h-[32px] cursor-pointer items-center gap-1 rounded-lg border border-rose-400/30 bg-rose-500/15 px-2.5 text-xs font-medium transition-colors hover:bg-rose-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400"
                  >
                    <Icon name="refresh" size={12} />
                    <span>重試</span>
                  </button>
                </div>
              {:else if relaysLoading}
                <div class="space-y-3">
                  {#each [1, 2] as n (n)}
                    <div class="h-32 animate-pulse rounded-xl bg-zinc-900/90"></div>
                  {/each}
                </div>
              {:else if displayRelays.length === 0}
                <div
                  class="flex flex-col items-center justify-center rounded-xl border border-dashed border-white/10 bg-zinc-950/40 px-6 py-12 text-center"
                >
                  <div
                    class="mb-3 flex h-12 w-12 items-center justify-center rounded-2xl border border-white/10 bg-zinc-900 text-zinc-400"
                  >
                    <Icon name="share" size={22} />
                  </div>
                  <h3 class="text-sm font-semibold text-zinc-100">尚未設定轉推目標</h3>
                  <p class="mt-1.5 max-w-sm text-xs leading-relaxed text-zinc-400">
                    新增抖音、Bilibili、YouTube、Twitch、Facebook 或自訂 RTMP(S) 目標，或從共享目標庫綁定既有目標，開播後將自動原畫直通轉推。
                  </p>
                  <div class="mt-5 flex flex-wrap items-center justify-center gap-2.5 max-sm:w-full max-sm:flex-col">
                    <button
                      type="button"
                      onclick={openBindRelayModal}
                      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/12 bg-zinc-900 px-4 text-xs font-medium text-zinc-200 transition-colors hover:border-white/22 hover:bg-zinc-800 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:w-full"
                    >
                      <Icon name="link" size={14} />
                      <span>綁定共享目標</span>
                    </button>
                    <button
                      type="button"
                      onclick={openCreateRelayModal}
                      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-emerald-500/30 bg-emerald-500/12 px-4 text-xs font-medium text-emerald-200 transition-colors hover:bg-emerald-500/20 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:w-full"
                    >
                      <Icon name="plus" size={14} />
                      <span>新增第一個轉推目標</span>
                    </button>
                  </div>
                </div>
              {:else}
                <div class="space-y-3.5">
                  {#each displayRelays as relay (relay.id)}
                    {const fullSecret = $derived(
                      relay.stream_secret === '' ? undefined : revealedSecrets[relay.id]
                    )}
                    {const secretLoading = $derived(Boolean(secretLoadingIds[relay.id]))}
                    {const toggling = $derived(relaysStore.isToggling(relay.id))}
                    {const restarting = $derived(relaysStore.isRestarting(relay.id))}
                    {const isLive = $derived(selectedLiveStream !== null)}
                    {const isOneTimeMissingSecret = $derived(relay.is_one_time && relay.stream_secret === '')}
                    {const needsOneTimeSecret = $derived(relay.is_one_time && (relay.stream_secret === '' || relay.state === 'awaiting_secret'))}
                    {const relayBoundIds = $derived(boundKeyIds(relay))}
                    {const isSharedRelay = $derived(
                      relayBoundIds.length > 1 ||
                        relayBoundIds.some((id) => id !== selectedKey.id)
                    )}
                    {const canManage = $derived(canManageRelay(relay))}
                    {const relayOwnerName = $derived(userById.get(relay.user_id)?.username)}
                    {const unbinding = $derived(Boolean(unbindingRelayIds[relay.id]))}

                    <div class="rounded-xl border border-white/9 bg-zinc-950/60 p-4 transition-colors hover:border-white/15 sm:p-5">
                      <div class="flex items-start justify-between gap-3">
                        <div class="min-w-0 flex-1 space-y-1.5">
                          <div class="flex flex-wrap items-center gap-2">
                            <PlatformBadge platform={relay.platform} />
                            <h3 class="truncate text-sm font-semibold text-zinc-100">
                              {relay.name}
                            </h3>
                            {#if isSharedRelay}
                              <span
                                title={`已綁定：${boundKeysTitle(relayBoundIds)}`}
                                class="inline-flex shrink-0 items-center gap-1 rounded-md border border-violet-500/30 bg-violet-500/10 px-1.5 py-0.5 text-[10px] font-medium whitespace-nowrap text-violet-300"
                              >
                                <Icon name="link" size={10} />
                                <span>共享 · {relayBoundIds.length} 把金鑰</span>
                                <span class="sr-only">，已綁定：{boundKeysTitle(relayBoundIds)}</span>
                              </span>
                            {/if}
                            {#if relay.is_one_time}
                              <span
                                class="inline-flex shrink-0 items-center rounded-md border border-sky-500/30 bg-sky-500/10 px-1.5 py-0.5 text-[10px] font-medium whitespace-nowrap text-sky-300"
                              >
                                一次性
                              </span>
                            {/if}
                            <StatusBadge state={relay.state} />
                          </div>
                          <div class="font-mono-num break-all text-xs text-zinc-400">
                            {relay.rtmp_url}
                          </div>
                          {#if !canManage}
                            <p class="flex items-center gap-1.5 text-xs text-amber-300/90">
                              <Icon name="lock" size={12} class="shrink-0" />
                              <span>
                                {#if relayOwnerName}
                                  由「{relayOwnerName}」擁有 · 僅可解除綁定
                                {:else}
                                  由其他使用者擁有 · 僅可解除綁定
                                {/if}
                              </span>
                            </p>
                          {/if}
                        </div>

                        <div class="flex shrink-0 items-center gap-2.5 pt-0.5">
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

                      {#if relay.state === 'awaiting_secret'}
                        <div
                          class="mt-3 flex flex-col gap-2.5 rounded-xl border border-sky-500/25 bg-sky-500/10 px-3.5 py-2.5 text-xs leading-relaxed text-sky-200 sm:flex-row sm:items-center sm:justify-between"
                        >
                          <div class="flex min-w-0 items-start gap-2">
                            <Icon name="info" size={14} class="mt-0.5 shrink-0 text-sky-400" />
                            <span class="min-w-0">
                              {#if canManage}
                                一次性串流：請先設定本次串流碼，開播後才會轉推；直播結束後會自動清除。
                              {:else}
                                一次性串流：尚未設定本次串流碼，需由目標擁有者設定後才會轉推。
                              {/if}
                            </span>
                          </div>
                          {#if canManage}
                            <button
                              type="button"
                              onclick={() => openSecretModal(relay)}
                              class="inline-flex min-h-[32px] shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-lg border border-sky-400/35 bg-sky-500/20 px-3 text-xs font-medium text-sky-100 transition-colors hover:bg-sky-500/30 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-sky-400 max-sm:min-h-[38px] max-sm:w-full"
                            >
                              <Icon name="key" size={13} />
                              <span>設定本次串流碼</span>
                            </button>
                          {/if}
                        </div>
                      {/if}

                      <!-- Secret Reveal Row -->
                      <div class="mt-3 flex flex-col gap-2 rounded-xl border border-white/8 bg-zinc-900/75 px-3 py-2.5 sm:flex-row sm:items-center">
                        <div class="flex min-w-0 flex-1 items-baseline gap-2 sm:items-center">
                          <span class="shrink-0 text-[11px] font-medium text-zinc-400">推流碼</span>
                          {#if isOneTimeMissingSecret && fullSecret === undefined}
                            <span class="min-w-0 flex-1 text-xs text-sky-300/90">
                              尚未設定本次串流碼
                            </span>
                          {:else}
                            <span class="font-mono-num min-w-0 flex-1 break-all text-xs text-zinc-200">
                              {fullSecret !== undefined ? fullSecret : relay.stream_secret}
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
                        <p class="mt-1.5 text-[11px] text-amber-300/90">
                          已顯示完整推流碼，將於 30 秒後或切換金鑰時自動隱藏。
                        </p>
                      {/if}

                      <!-- Live telemetry when streaming -->
                      {#if isLive}
                        <div class="mt-3 flex flex-wrap items-center gap-x-4 gap-y-1.5 text-xs text-zinc-400">
                          <span class="font-mono-num">
                            碼率 <span class="text-purple-300">{formatBitrate(relay.bitrate_kbps)}</span>
                          </span>
                          <span class="font-mono-num">
                            丟包 <span class={relay.dropped_frames > 0 ? 'text-amber-300' : 'text-zinc-200'}>{relay.dropped_frames}</span>
                          </span>
                          <span class="font-mono-num">
                            重連 <span class="text-zinc-200">{relay.reconnect_count}</span>
                          </span>
                        </div>
                      {/if}

                      {#if relay.last_error}
                        {const errorHint = $derived(relayErrorHint(relay.last_error))}
                        <div
                          title={relay.last_error}
                          class="mt-2.5 flex items-start gap-1.5 rounded-lg border border-rose-500/25 bg-rose-500/10 px-3 py-2 text-xs text-rose-300"
                        >
                          <Icon name="alert" size={14} class="mt-0.5 shrink-0 text-rose-400" />
                          <div class="min-w-0 flex-1">
                            {#if errorHint}
                              <p class="break-words font-medium leading-snug">{errorHint}</p>
                              <p class="mt-1 break-words font-mono text-[11px] leading-snug text-rose-300/70">{relay.last_error}</p>
                            {:else}
                              <span class="block break-words">{relay.last_error}</span>
                            {/if}
                          </div>
                        </div>
                      {/if}

                      <!-- Footer actions -->
                      <div class="mt-3.5 flex flex-wrap items-center justify-between gap-2 border-t border-white/6 pt-3">
                        <div class="flex items-center gap-2">
                          {#if canManage && isLive && relay.stream_secret !== '' && relay.state !== 'awaiting_secret'}
                            <button
                              type="button"
                              disabled={restarting || !relay.is_enabled}
                              onclick={() => handleRestartRelay(relay)}
                              class="inline-flex min-h-[34px] cursor-pointer items-center gap-1.5 rounded-lg border border-white/10 bg-zinc-800 px-3 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-45 max-sm:min-h-[40px]"
                            >
                              <Icon name={restarting ? 'spinner' : 'refresh'} size={13} />
                              <span>強制重連</span>
                            </button>
                          {/if}
                        </div>

                        <div class="flex flex-wrap items-center gap-1.5">
                          {#if canManage}
                            <button
                              type="button"
                              onclick={() => openEditRelayModal(relay)}
                              class="inline-flex min-h-[34px] cursor-pointer items-center gap-1 rounded-lg px-2.5 text-xs font-medium text-zinc-300 transition-colors hover:bg-white/8 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 max-sm:min-h-[40px]"
                            >
                              <Icon name="edit" size={13} />
                              <span>編輯</span>
                            </button>
                          {/if}
                          <button
                            type="button"
                            disabled={unbinding}
                            onclick={() => requestUnbindRelay(relay)}
                            class="inline-flex min-h-[34px] cursor-pointer items-center gap-1 rounded-lg px-2.5 text-xs font-medium text-zinc-300 transition-colors hover:bg-amber-500/12 hover:text-amber-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-amber-400/70 disabled:cursor-not-allowed disabled:opacity-50 max-sm:min-h-[40px]"
                          >
                            <Icon name={unbinding ? 'spinner' : 'unlink'} size={13} />
                            <span>解除綁定</span>
                          </button>
                          {#if canManage}
                            <button
                              type="button"
                              onclick={() => (deleteRelayTarget = relay)}
                              class="inline-flex min-h-[34px] cursor-pointer items-center gap-1 rounded-lg px-2.5 text-xs font-medium text-rose-300 transition-colors hover:bg-rose-500/12 hover:text-rose-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400/70 max-sm:min-h-[40px]"
                            >
                              <Icon name="trash" size={13} />
                              <span>刪除</span>
                            </button>
                          {/if}
                        </div>
                      </div>
                    </div>
                  {/each}
                </div>
              {/if}
            </div>
          {/if}
        </Card>
      </section>
    </div>
  {/if}
</div>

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
        <div class="flex items-center gap-2">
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

<!-- Create / Edit Relay Modal -->
<Modal
  open={relayModalOpen}
  title={editingRelay ? '編輯轉推目標' : '新增轉推目標'}
  description="支援 rtmp:// 與 rtmps:// 位址，可透過平台預設按鈕快速填入伺服器。"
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
          此為共享轉推目標，變更會套用到所有已綁定的 {boundKeyIds(editingRelay).length} 把推流金鑰（{boundKeysTitle(boundKeyIds(editingRelay))}）。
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
          適合每次開播都會產生新串流碼的平台（例如 Facebook）。直播結束後會自動清除本次串流碼，下次開播前再輸入即可。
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
        {#if secretModalRelay.is_enabled}
          儲存後會立即套用{#if secretModalHasAnyLive}（{#if !selectedLiveStream && secretModalOtherLiveIds.length > 0}其他綁定金鑰「{liveBoundKeysTitle(secretModalOtherLiveIds)}」正在直播，直播中的綁定金鑰會以新串流碼重新連線或啟動轉推{:else if selectedLiveStream && secretModalOtherLiveIds.length > 0}目前金鑰與「{liveBoundKeysTitle(secretModalOtherLiveIds)}」正在直播，直播中的綁定金鑰會以新串流碼重新連線或啟動轉推{:else}直播中的綁定金鑰會以新串流碼重新連線或啟動轉推{/if}）{/if}。共享一次性目標：只要仍有綁定金鑰正在直播，本場串流碼會保留到最後一把直播中的金鑰結束才清除。若在直播中把它改成新的串流碼，新碼會保留給下一場。
        {:else}
          此轉推目標目前停用；儲存後需先啟用它才會開始轉推。共享一次性目標：只要仍有綁定金鑰正在直播，本場串流碼會保留到最後一把直播中的金鑰結束才清除。若在直播中把它改成新的串流碼，新碼會保留給下一場。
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
            class="font-mono-num block min-h-[42px] w-full rounded-xl border border-white/12 bg-zinc-900/80 pr-11 pl-3.5 text-sm text-zinc-100 placeholder:font-sans placeholder:text-zinc-500 focus:border-sky-400/60 focus:outline-none focus:ring-2 focus:ring-sky-400/25"
          />
          <button
            type="button"
            onclick={() => (secretModalShow = !secretModalShow)}
            aria-label={secretModalShow ? '隱藏串流碼' : '顯示串流碼'}
            aria-pressed={secretModalShow}
            class="absolute inset-y-0 right-0 flex w-11 cursor-pointer items-center justify-center rounded-r-xl text-zinc-400 transition-colors hover:text-zinc-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-sky-400/60"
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
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-2 rounded-xl bg-sky-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-sky-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-sky-400 disabled:opacity-60"
    >
      {#if secretModalSubmitting}
        <Icon name="spinner" size={16} />
      {/if}
      <span>儲存串流碼</span>
    </button>
  {/snippet}
</Modal>

<!-- Bind / Manage Shared Relay Target Modal -->
<Modal
  open={bindModalOpen}
  title={selectedKey ? '綁定共享轉推目標' : '共享轉推目標庫'}
  description={selectedKey
    ? `將既有共享轉推目標綁定至「${selectedKey.title || maskSecret(selectedKey.stream_key)}」。設定與串流碼會由所有已綁定金鑰共用。`
    : '管理既有的共享轉推目標。可編輯設定或刪除不再使用的目標。'}
  size="lg"
  onclose={closeBindRelayModal}
  dismissible={bindingRelayId === null}
>
  <div class="space-y-4">
    {#if bindActionError}
      <div
        role="alert"
        class="flex items-start gap-2 rounded-xl border border-rose-500/30 bg-rose-500/10 px-3.5 py-2.5 text-xs text-rose-200"
      >
        <Icon name="alert" size={15} class="mt-0.5 shrink-0 text-rose-400" />
        <span>{bindActionError}</span>
      </div>
    {/if}

    {#if libraryLoading}
      <div class="space-y-3">
        {#each [1, 2, 3] as n (n)}
          <div class="h-24 animate-pulse rounded-xl bg-zinc-900/90"></div>
        {/each}
      </div>
    {:else if libraryError}
      <div
        role="alert"
        class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-rose-500/30 bg-rose-500/10 px-4 py-3 text-xs text-rose-200"
      >
        <div class="flex items-center gap-2">
          <Icon name="alert" size={15} class="shrink-0 text-rose-400" />
          <span>{libraryError}</span>
        </div>
        <button
          type="button"
          onclick={loadLibraryRelays}
          class="inline-flex min-h-[32px] cursor-pointer items-center gap-1 rounded-lg border border-rose-400/30 bg-rose-500/15 px-2.5 text-xs font-medium transition-colors hover:bg-rose-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400"
        >
          <Icon name="refresh" size={12} />
          <span>重試</span>
        </button>
      </div>
    {:else if libraryRelays.length === 0}
      <div
        class="flex flex-col items-center justify-center rounded-xl border border-dashed border-white/10 bg-zinc-950/40 px-6 py-10 text-center"
      >
        <div
          class="mb-3 flex h-11 w-11 items-center justify-center rounded-2xl border border-white/10 bg-zinc-900 text-zinc-400"
        >
          <Icon name="link" size={20} />
        </div>
        {#if selectedKey}
          <p class="text-sm font-medium text-zinc-200">目前沒有可綁定的共享轉推目標，請先新增轉推目標</p>
          <button
            type="button"
            onclick={() => {
              closeBindRelayModal();
              openCreateRelayModal();
            }}
            class="mt-4 inline-flex min-h-[38px] cursor-pointer items-center gap-1.5 rounded-xl border border-emerald-500/30 bg-emerald-500/12 px-4 text-xs font-medium text-emerald-200 transition-colors hover:bg-emerald-500/20 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
          >
            <Icon name="plus" size={14} />
            <span>新增轉推目標</span>
          </button>
        {:else}
          <p class="text-sm font-medium text-zinc-200">尚未建立任何共享轉推目標</p>
        {/if}
      </div>
    {:else if selectedKey && bindableRelays.length === 0}
      <div
        class="flex flex-col items-center justify-center rounded-xl border border-dashed border-white/10 bg-zinc-950/40 px-6 py-10 text-center"
      >
        <div
          class="mb-3 flex h-11 w-11 items-center justify-center rounded-2xl border border-white/10 bg-zinc-900 text-emerald-400"
        >
          <Icon name="check" size={20} />
        </div>
        <p class="text-sm font-medium text-zinc-200">共享目標庫中的所有轉推目標皆已綁定至此推流金鑰</p>
        <p class="mt-1 text-xs text-zinc-400">如需加入新的平台目標，請點擊「新增轉推目標」。</p>
        <button
          type="button"
          onclick={() => {
            closeBindRelayModal();
            openCreateRelayModal();
          }}
          class="mt-4 inline-flex min-h-[38px] cursor-pointer items-center gap-1.5 rounded-xl border border-emerald-500/30 bg-emerald-500/12 px-4 text-xs font-medium text-emerald-200 transition-colors hover:bg-emerald-500/20 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
        >
          <Icon name="plus" size={14} />
          <span>新增轉推目標</span>
        </button>
      </div>
    {:else}
      <div class="space-y-3">
        {#each displayedLibraryRelays as relay (relay.id)}
          {const boundIds = $derived(boundKeyIds(relay))}
          {const isBindingThis = $derived(bindingRelayId === relay.id)}
          {const owner = $derived(userById.get(relay.user_id))}
          <div
            class="flex flex-col gap-3 rounded-xl border border-white/10 bg-zinc-900/65 p-4 transition-colors hover:border-white/18 sm:flex-row sm:items-center sm:justify-between"
          >
            <div class="min-w-0 flex-1 space-y-1.5">
              <div class="flex flex-wrap items-center gap-2">
                <PlatformBadge platform={relay.platform} />
                <span class="truncate text-sm font-semibold text-zinc-100">{relay.name}</span>
                {#if relay.is_one_time}
                  <span
                    class="inline-flex shrink-0 items-center rounded-md border border-sky-500/30 bg-sky-500/10 px-1.5 py-0.5 text-[10px] font-medium whitespace-nowrap text-sky-300"
                  >
                    一次性
                  </span>
                {/if}
                <span
                  class={`inline-flex shrink-0 items-center rounded-md border px-1.5 py-0.5 text-[10px] font-medium whitespace-nowrap ${
                    relay.is_enabled
                      ? 'border-emerald-500/25 bg-emerald-500/10 text-emerald-300'
                      : 'border-white/10 bg-zinc-800/80 text-zinc-400'
                  }`}
                >
                  {relay.is_enabled ? '已啟用' : '已停用'}
                </span>
              </div>

              <div class="font-mono-num break-all text-xs text-zinc-400">{relay.rtmp_url}</div>

              <div class="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
                <span class="text-zinc-400">
                  推流碼：
                  {#if relay.stream_secret === ''}
                    <span class={relay.is_one_time ? 'text-sky-300/90' : 'text-zinc-500'}>尚未設定</span>
                  {:else}
                    <span class="font-mono-num break-all text-zinc-200">{relay.stream_secret}</span>
                  {/if}
                </span>
                <span class="text-zinc-600 max-sm:hidden">·</span>
                <span
                  title={boundIds.length > 0 ? boundKeysTitle(boundIds) : undefined}
                  class="text-zinc-300"
                >
                  {boundIds.length > 0 ? `已綁定 ${boundIds.length} 把金鑰` : '尚未綁定任何金鑰'}
                  {#if boundIds.length > 0}
                    <span class="sr-only">（{boundKeysTitle(boundIds)}）</span>
                  {/if}
                </span>
                {#if authStore.isAdmin && owner && (selectedKey ? relay.user_id !== selectedKey.user_id : relay.user_id !== (authStore.user?.id ?? -1))}
                  <span class="text-zinc-600 max-sm:hidden">·</span>
                  <span class="text-zinc-400">擁有者 {owner.username}</span>
                {/if}
              </div>
            </div>

            <div class="flex shrink-0 flex-wrap items-center gap-1.5 sm:justify-end">
              <button
                type="button"
                disabled={bindingRelayId !== null}
                aria-label={`編輯「${relay.name}」`}
                onclick={() => handleEditFromLibrary(relay)}
                class="inline-flex min-h-[36px] cursor-pointer items-center justify-center gap-1 rounded-lg px-2.5 text-xs font-medium text-zinc-300 transition-colors hover:bg-white/8 hover:text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-50 max-sm:min-h-[38px]"
              >
                <Icon name="edit" size={13} />
                <span>編輯</span>
              </button>
              <button
                type="button"
                disabled={bindingRelayId !== null}
                aria-label={`刪除「${relay.name}」`}
                onclick={() => handleDeleteFromLibrary(relay)}
                class="inline-flex min-h-[36px] cursor-pointer items-center justify-center gap-1 rounded-lg px-2.5 text-xs font-medium text-rose-300 transition-colors hover:bg-rose-500/12 hover:text-rose-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-rose-400/70 disabled:cursor-not-allowed disabled:opacity-50 max-sm:min-h-[38px]"
              >
                <Icon name="trash" size={13} />
                <span>刪除</span>
              </button>
              {#if selectedKey}
                <button
                  type="button"
                  disabled={bindingRelayId !== null}
                  aria-label={`綁定「${relay.name}」`}
                  onclick={() => handleBindRelay(relay)}
                  class="inline-flex min-h-[38px] shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-xl bg-emerald-500 px-3.5 text-xs font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:cursor-not-allowed disabled:opacity-55 max-sm:flex-1"
                >
                  <Icon name={isBindingThis ? 'spinner' : 'link'} size={14} />
                  <span>綁定</span>
                </button>
              {/if}
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </div>

  {#snippet footer()}
    <button
      type="button"
      disabled={bindingRelayId !== null}
      onclick={closeBindRelayModal}
      class="inline-flex min-h-[40px] cursor-pointer items-center justify-center rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:opacity-50"
    >
      關閉
    </button>
  {/snippet}
</Modal>

<!-- Delete Stream Key Confirm -->
<ConfirmDialog
  open={deleteKeyTarget !== null}
  title="確認刪除推流金鑰"
  message={deleteKeyTarget
    ? `確定要刪除「${deleteKeyTarget.title || maskSecret(deleteKeyTarget.stream_key)}」嗎？此操作將立即中斷正在進行的推流，並解除其所有轉推目標綁定（共享轉推目標本身會保留）。`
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
    ? `「${disableKeyTarget.title || maskSecret(disableKeyTarget.stream_key)}」目前正在直播中。停用後將立即踢出推流並中斷所有轉推，確定要繼續嗎？`
    : ''}
  confirmLabel="停用並中斷"
  tone="warning"
  busy={disableKeyTarget ? Boolean(keyTogglePendingIds[disableKeyTarget.id]) : false}
  onconfirm={() => {
    if (disableKeyTarget) executeToggleKey(disableKeyTarget, false);
  }}
  oncancel={() => (disableKeyTarget = null)}
/>

<!-- Unbind Live Relay Confirm -->
<ConfirmDialog
  open={unbindRelayTarget !== null}
  title="確認解除綁定"
  message={unbindRelayTarget && selectedKey
    ? `確定要從「${selectedKey.title || maskSecret(selectedKey.stream_key)}」解除綁定「${unbindRelayTarget.name}」嗎？此金鑰的該平台轉推輸出將立即停止，共享轉推目標本身會保留在目標庫中${boundKeyIds(unbindRelayTarget).length > 1 ? '，其他已綁定金鑰不受影響' : ''}。`
    : ''}
  confirmLabel="確認解除"
  tone="warning"
  busy={unbindRelayTarget ? Boolean(unbindingRelayIds[unbindRelayTarget.id]) : false}
  onconfirm={() => {
    if (unbindRelayTarget && selectedKey) {
      executeUnbindRelay(selectedKey.id, unbindRelayTarget);
    }
  }}
  oncancel={() => {
    if (unbindRelayTarget && unbindingRelayIds[unbindRelayTarget.id]) return;
    unbindRelayTarget = null;
  }}
/>

<!-- Delete Relay Confirm -->
<ConfirmDialog
  open={deleteRelayTarget !== null}
  title="確認刪除轉推目標"
  message={deleteRelayTarget
    ? boundKeyIds(deleteRelayTarget).length > 1
      ? `確定要刪除「${deleteRelayTarget.name}」嗎？此為共享轉推目標，已綁定 ${boundKeyIds(deleteRelayTarget).length} 把推流金鑰；刪除後將從所有金鑰移除，正在轉推的輸出也會立即停止。`
      : `確定要移除轉推目標「${deleteRelayTarget.name}」嗎？若目前正在轉推，將立即停止該平台輸出。`
    : ''}
  confirmLabel="確認刪除"
  busy={deletingRelay}
  onconfirm={confirmDeleteRelay}
  oncancel={() => {
    if (!deletingRelay) deleteRelayTarget = null;
  }}
/>
