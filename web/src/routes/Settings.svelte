<script lang="ts">
  import { onMount } from 'svelte';
  import { api, ApiError } from '../lib/api';
  import Card from '../lib/components/Card.svelte';
  import ConfirmDialog from '../lib/components/ConfirmDialog.svelte';
  import CopyButton from '../lib/components/CopyButton.svelte';
  import Icon from '../lib/components/Icon.svelte';
  import RcloneWizard from '../lib/components/RcloneWizard.svelte';
  import Toggle from '../lib/components/Toggle.svelte';
  import { formatBytes, formatDateTime } from '../lib/format';
  import { t, tPlural, type MessageKey } from '../lib/i18n/index.svelte';
  import { toast } from '../lib/stores/toast.svelte';
  import type {
    RecordingDestinationTestResult,
    RecordingSettings,
    RecordingSettingsOverrides,
    RecordingSettingsView
  } from '../lib/types';

  type FieldKey = keyof RecordingSettings;
  type FieldMode = 'override' | 'inherit';

  type BooleanFieldKey = 'enabled' | 'cloud_enabled' | 'keep_local';
  type NumericFieldKey =
    | 'max_size_mb'
    | 'max_total_gb'
    | 'retention_days'
    | 'segment_minutes'
    | 'segment_size_mb'
    | 'concurrency'
    | 'max_attempts';
  type TextFieldKey = 'cloud_remote' | 'rclone_bin' | 'rclone_config' | 'bwlimit';

  interface FormDraft {
    enabled: boolean;
    max_size_mb: string;
    max_total_gb: string;
    retention_days: string;
    segment_minutes: string;
    segment_size_mb: string;
    cloud_enabled: boolean;
    cloud_remote: string;
    rclone_bin: string;
    rclone_config: string;
    keep_local: boolean;
    concurrency: string;
    max_attempts: string;
    bwlimit: string;
  }

  type FieldModes = Record<FieldKey, FieldMode>;
  type FieldErrors = Partial<Record<FieldKey, string>>;

  const MAX_RCLONE_CONFIG_BYTES = 256 * 1024;
  const CONTROL_CHAR_RE = /[\u0000-\u001f\u007f]/;
  const INTEGER_RE = /^-?\d+$/;
  const REMOTE_NAME_ALLOWED_RE = /^[\p{L}\p{N}_\-+.@ ]+$/u;
  const WINDOWS_ABS_RE = /^[A-Za-z]:[\\/]/;

  const ALL_KEYS: readonly FieldKey[] = [
    'enabled',
    'max_size_mb',
    'max_total_gb',
    'retention_days',
    'segment_minutes',
    'segment_size_mb',
    'cloud_enabled',
    'cloud_remote',
    'rclone_bin',
    'rclone_config',
    'keep_local',
    'concurrency',
    'max_attempts',
    'bwlimit'
  ];

  const NUMERIC_SPECS: Readonly<
    Record<NumericFieldKey, { min: number; max: number; labelKey: MessageKey; helpKey: MessageKey }>
  > = {
    max_size_mb: {
      min: 0,
      max: 1048576,
      labelKey: 'settings.field.max_size_mb.label',
      helpKey: 'settings.field.max_size_mb.help'
    },
    max_total_gb: {
      min: 0,
      max: 1024,
      labelKey: 'settings.field.max_total_gb.label',
      helpKey: 'settings.field.max_total_gb.help'
    },
    retention_days: {
      min: 0,
      max: 3650,
      labelKey: 'settings.field.retention_days.label',
      helpKey: 'settings.field.retention_days.help'
    },
    segment_minutes: {
      min: 0,
      max: 1440,
      labelKey: 'settings.field.segment_minutes.label',
      helpKey: 'settings.field.segment_minutes.help'
    },
    segment_size_mb: {
      min: 0,
      max: 1048576,
      labelKey: 'settings.field.segment_size_mb.label',
      helpKey: 'settings.field.segment_size_mb.help'
    },
    concurrency: {
      min: 1,
      max: 8,
      labelKey: 'settings.field.concurrency.label',
      helpKey: 'settings.field.concurrency.help'
    },
    max_attempts: {
      min: 1,
      max: 100,
      labelKey: 'settings.field.max_attempts.label',
      helpKey: 'settings.field.max_attempts.help'
    }
  };

  const LOCAL_NUMERIC_KEYS: readonly NumericFieldKey[] = [
    'max_size_mb',
    'max_total_gb',
    'retention_days',
    'segment_minutes',
    'segment_size_mb'
  ];

  const CLOUD_NUMERIC_KEYS: readonly NumericFieldKey[] = ['concurrency', 'max_attempts'];

  const TEXT_FIELD_MAX: Readonly<Record<'rclone_bin' | 'rclone_config' | 'bwlimit', number>> = {
    rclone_bin: 1024,
    rclone_config: 1024,
    bwlimit: 256
  };

  const EMPTY_DRAFT: FormDraft = {
    enabled: false,
    max_size_mb: '0',
    max_total_gb: '0',
    retention_days: '0',
    segment_minutes: '0',
    segment_size_mb: '0',
    cloud_enabled: false,
    cloud_remote: '',
    rclone_bin: 'rclone',
    rclone_config: '',
    keep_local: false,
    concurrency: '1',
    max_attempts: '1',
    bwlimit: ''
  };

  const EMPTY_MODES: FieldModes = {
    enabled: 'inherit',
    max_size_mb: 'inherit',
    max_total_gb: 'inherit',
    retention_days: 'inherit',
    segment_minutes: 'inherit',
    segment_size_mb: 'inherit',
    cloud_enabled: 'inherit',
    cloud_remote: 'inherit',
    rclone_bin: 'inherit',
    rclone_config: 'inherit',
    keep_local: 'inherit',
    concurrency: 'inherit',
    max_attempts: 'inherit',
    bwlimit: 'inherit'
  };

  let savedView = $state<RecordingSettingsView | null>(null);
  let draft = $state<FormDraft>({ ...EMPTY_DRAFT });
  let modes = $state<FieldModes>({ ...EMPTY_MODES });

  let loading = $state(true);
  let loaded = $state(false);
  let loadError = $state<string | null>(null);

  let saving = $state(false);
  let saveError = $state<string | null>(null);
  let enabledAutoTurnedOffCloud = $state(false);

  let resetting = $state(false);
  let resetConfirmOpen = $state(false);

  let testing = $state(false);
  let testResult = $state<RecordingDestinationTestResult | null>(null);
  let testHttpError = $state<string | null>(null);

  // Write-only rclone.conf state
  let rcloneConfigContent = $state('');
  let writingConfig = $state(false);
  let configWriteConfirmOpen = $state(false);
  let configWriteError = $state<string | null>(null);
  let lastConfigWrite = $state<{ path: string; bytes: number } | null>(null);
  let wizardOpen = $state(false);

  let requestSeq = 0;
  let destroyed = false;
  const textEncoder = new TextEncoder();

  function hasOverride(overrides: RecordingSettingsOverrides, key: FieldKey): boolean {
    return (
      Object.prototype.hasOwnProperty.call(overrides, key) &&
      overrides[key] !== undefined &&
      overrides[key] !== null
    );
  }

  function viewToDraft(settings: RecordingSettings): FormDraft {
    return {
      enabled: settings.enabled,
      max_size_mb: String(settings.max_size_mb),
      max_total_gb: String(settings.max_total_gb),
      retention_days: String(settings.retention_days),
      segment_minutes: String(settings.segment_minutes),
      segment_size_mb: String(settings.segment_size_mb),
      cloud_enabled: settings.cloud_enabled,
      cloud_remote: settings.cloud_remote,
      rclone_bin: settings.rclone_bin,
      rclone_config: settings.rclone_config,
      keep_local: settings.keep_local,
      concurrency: String(settings.concurrency),
      max_attempts: String(settings.max_attempts),
      bwlimit: settings.bwlimit
    };
  }

  function viewToModes(overrides: RecordingSettingsOverrides): FieldModes {
    const next: FieldModes = { ...EMPTY_MODES };
    for (const key of ALL_KEYS) {
      next[key] = hasOverride(overrides, key) ? 'override' : 'inherit';
    }
    return next;
  }

  function applyView(view: RecordingSettingsView, preserveDraft = false) {
    savedView = view;
    if (!preserveDraft) {
      draft = viewToDraft(view.settings);
      modes = viewToModes(view.overrides);
      enabledAutoTurnedOffCloud = false;
    }
  }

  function formatDefaultValue(key: FieldKey): string {
    if (!savedView) return '—';
    const val = savedView.defaults[key];
    if (typeof val === 'boolean') {
      return val ? t('settings.envValueOn') : t('settings.envValueOff');
    }
    if (typeof val === 'number') {
      return val.toLocaleString('en-US');
    }
    return val === '' ? t('settings.envValueEmpty') : val;
  }

  function validateOptionText(value: string, maxLen: number): string | null {
    if (value.length > maxLen) {
      return t('settings.validation.maxLength', { max: maxLen.toLocaleString('en-US') });
    }
    if (value.startsWith('-')) {
      return t('settings.validation.noLeadingDash');
    }
    if (CONTROL_CHAR_RE.test(value)) {
      return t('settings.validation.noControlChars');
    }
    return null;
  }

  function validateRemote(raw: string): string | null {
    const remote = raw.trim();
    if (!remote) {
      return t('settings.validation.remoteRequired');
    }
    if (remote.length > 1024) {
      return t('settings.validation.maxLength', { max: '1,024' });
    }
    if (remote.startsWith('-')) {
      return t('settings.validation.noLeadingDash');
    }
    if (CONTROL_CHAR_RE.test(remote)) {
      return t('settings.validation.noControlChars');
    }
    for (const seg of remote.split(/[/\\]/)) {
      if (seg === '..') {
        return t('settings.validation.remoteNoDotDot');
      }
    }
    const colon = remote.indexOf(':');
    if (colon >= 0) {
      const isDrive =
        colon === 1 &&
        remote.length > 2 &&
        (remote[2] === '/' || remote[2] === '\\') &&
        /[A-Za-z]/.test(remote[0]);
      if (!isDrive) {
        const name = remote.slice(0, colon);
        if (!name) {
          return t('settings.validation.remoteEmptyName');
        }
        if (name.includes(',')) {
          return t('settings.validation.remoteNoComma');
        }
        if (name.startsWith('-') || name.startsWith(' ') || name.endsWith(' ')) {
          return t('settings.validation.remoteInvalidName');
        }
        if (!REMOTE_NAME_ALLOWED_RE.test(name)) {
          for (const ch of name) {
            if (!REMOTE_NAME_ALLOWED_RE.test(ch)) {
              return t('settings.validation.remoteInvalidChar', { char: ch });
            }
          }
          return t('settings.validation.remoteInvalidName');
        }
      }
    }
    return null;
  }

  function isValidRcloneConfigPath(raw: string): boolean {
    const path = raw.trim();
    if (!path || path.length > 1024) return false;
    if (path.startsWith('-')) return false;
    if (CONTROL_CHAR_RE.test(path)) return false;
    if (!(path.startsWith('/') || WINDOWS_ABS_RE.test(path))) return false;
    const segments = path.split(/[/\\]/);
    if (segments.some((seg) => seg === '..')) return false;
    const nonEmpty = segments.filter((seg) => seg !== '');
    const base = (nonEmpty[nonEmpty.length - 1] ?? '').toLowerCase();
    return base !== '.' && base.endsWith('.conf');
  }

  function validateNumeric(raw: string, min: number, max: number): string | null {
    const trimmed = raw.trim();
    if (!trimmed || !INTEGER_RE.test(trimmed)) {
      return t('settings.validation.integerRequired');
    }
    const parsed = Number.parseInt(trimmed, 10);
    if (!Number.isSafeInteger(parsed) || parsed < min || parsed > max) {
      return t('settings.validation.range', {
        min: min.toLocaleString('en-US'),
        max: max.toLocaleString('en-US')
      });
    }
    return null;
  }

  const fieldErrors = $derived.by<FieldErrors>(() => {
    if (!savedView) return {};
    const errs: FieldErrors = {};

    for (const key of Object.keys(NUMERIC_SPECS) as NumericFieldKey[]) {
      const spec = NUMERIC_SPECS[key];
      const msg = validateNumeric(draft[key], spec.min, spec.max);
      if (msg) errs[key] = msg;
    }

    const rcloneBin = draft.rclone_bin.trim() || 'rclone';
    const rcloneBinErr = validateOptionText(rcloneBin, TEXT_FIELD_MAX.rclone_bin);
    if (rcloneBinErr) errs.rclone_bin = rcloneBinErr;

    const rcloneConfigErr = validateOptionText(
      draft.rclone_config.trim(),
      TEXT_FIELD_MAX.rclone_config
    );
    if (rcloneConfigErr) errs.rclone_config = rcloneConfigErr;

    const bwlimitErr = validateOptionText(draft.bwlimit.trim(), TEXT_FIELD_MAX.bwlimit);
    if (bwlimitErr) errs.bwlimit = bwlimitErr;

    if (draft.cloud_enabled && !draft.enabled) {
      errs.cloud_enabled = t('settings.validation.cloudRequiresEnabled');
    }

    const trimmedRemote = draft.cloud_remote.trim();
    if (draft.cloud_enabled || trimmedRemote !== '') {
      const remoteErr = validateRemote(trimmedRemote);
      if (remoteErr) errs.cloud_remote = remoteErr;
    }

    return errs;
  });

  const hasValidationErrors = $derived(Object.keys(fieldErrors).length > 0);

  const savedOverrideCount = $derived.by(() => {
    if (!savedView) return 0;
    return ALL_KEYS.filter((k) => hasOverride(savedView!.overrides, k)).length;
  });

  const draftOverrideCount = $derived(ALL_KEYS.filter((k) => modes[k] === 'override').length);

  const isDirty = $derived.by(() => {
    if (!savedView) return false;
    const ov = savedView.overrides;
    for (const key of ALL_KEYS) {
      const savedMode: FieldMode = hasOverride(ov, key) ? 'override' : 'inherit';
      if (modes[key] !== savedMode) return true;
      if (modes[key] === 'override') {
        if (key === 'enabled' || key === 'cloud_enabled' || key === 'keep_local') {
          if (draft[key] !== ov[key]) return true;
        } else if (key === 'rclone_bin') {
          const normalized = draft.rclone_bin.trim() || 'rclone';
          const savedNormalized = (ov.rclone_bin ?? '').trim() || 'rclone';
          if (normalized !== savedNormalized) return true;
        } else if (key === 'cloud_remote' || key === 'rclone_config' || key === 'bwlimit') {
          if (draft[key].trim() !== (ov[key] ?? '').trim()) return true;
        } else {
          if (draft[key].trim() !== String(ov[key])) return true;
        }
      }
    }
    return false;
  });

  const isConfigPathDirty = $derived.by(() => {
    if (!savedView) return false;
    const ov = savedView.overrides;
    const savedMode: FieldMode = hasOverride(ov, 'rclone_config') ? 'override' : 'inherit';
    if (modes.rclone_config !== savedMode) return true;
    return modes.rclone_config === 'override' && draft.rclone_config.trim() !== (ov.rclone_config ?? '').trim();
  });

  const savedRemote = $derived((savedView?.settings.cloud_remote ?? '').trim());
  const savedConfigPath = $derived((savedView?.settings.rclone_config ?? '').trim());
  const savedConfigPathValid = $derived(
    savedConfigPath !== '' && isValidRcloneConfigPath(savedConfigPath)
  );
  const rcloneConfigBytes = $derived(textEncoder.encode(rcloneConfigContent).byteLength);
  const rcloneConfigHasNul = $derived(rcloneConfigContent.includes('\0'));
  const rcloneConfigTooLarge = $derived(rcloneConfigBytes > MAX_RCLONE_CONFIG_BYTES);

  const canSave = $derived(
    loaded && !loading && !saving && !resetting && isDirty && !hasValidationErrors
  );
  const canReset = $derived(
    loaded && !loading && !saving && !resetting && (savedOverrideCount > 0 || isDirty)
  );
  const canTest = $derived(
    loaded && !loading && !saving && !resetting && !testing && !isDirty && savedRemote !== ''
  );
  const canWriteConfig = $derived(
    loaded &&
      !loading &&
      !writingConfig &&
      savedConfigPath !== '' &&
      savedConfigPathValid &&
      rcloneConfigContent.trim() !== '' &&
      !rcloneConfigTooLarge &&
      !rcloneConfigHasNul
  );

  const showStrongRcloneWarning = $derived(
    Boolean(
      savedView &&
        !savedView.status.rclone_available &&
        (savedView.settings.cloud_enabled || savedView.status.cloud_active || draft.cloud_enabled)
    )
  );

  const formBusy = $derived(saving || resetting);

  function setTextField(key: TextFieldKey, value: string) {
    draft = { ...draft, [key]: value };
    if (modes[key] !== 'override') {
      modes = { ...modes, [key]: 'override' };
    }
  }

  function setNumericField(key: NumericFieldKey, value: string) {
    draft = { ...draft, [key]: value };
    if (modes[key] !== 'override') {
      modes = { ...modes, [key]: 'override' };
    }
  }

  function setBooleanField(key: BooleanFieldKey, next: boolean) {
    if (key === 'enabled') {
      if (!next && draft.cloud_enabled) {
        draft = { ...draft, enabled: false, cloud_enabled: false };
        modes = { ...modes, enabled: 'override', cloud_enabled: 'override' };
        enabledAutoTurnedOffCloud = true;
      } else {
        draft = { ...draft, enabled: next };
        modes = { ...modes, enabled: 'override' };
        if (next) {
          enabledAutoTurnedOffCloud = false;
        }
      }
      return;
    }

    if (key === 'cloud_enabled') {
      if (next && !draft.enabled) return;
      draft = { ...draft, cloud_enabled: next };
      modes = { ...modes, cloud_enabled: 'override' };
      if (next) {
        enabledAutoTurnedOffCloud = false;
      }
      return;
    }

    draft = { ...draft, keep_local: next };
    modes = { ...modes, keep_local: 'override' };
  }

  function resetFieldToEnv(key: FieldKey) {
    if (!savedView || formBusy) return;
    const defVal = savedView.defaults[key];
    const nextModes: FieldModes = { ...modes, [key]: 'inherit' };
    let nextDraft: FormDraft;

    if (key === 'enabled') {
      const nextEnabled = Boolean(defVal);
      if (!nextEnabled && draft.cloud_enabled) {
        nextDraft = { ...draft, enabled: false, cloud_enabled: false };
        nextModes.cloud_enabled = savedView.defaults.cloud_enabled ? 'override' : nextModes.cloud_enabled;
        enabledAutoTurnedOffCloud = true;
      } else {
        nextDraft = { ...draft, enabled: nextEnabled };
        if (nextEnabled) enabledAutoTurnedOffCloud = false;
      }
    } else if (key === 'cloud_enabled') {
      nextDraft = { ...draft, cloud_enabled: Boolean(defVal) };
      if (Boolean(defVal)) enabledAutoTurnedOffCloud = false;
    } else if (key === 'keep_local') {
      nextDraft = { ...draft, keep_local: Boolean(defVal) };
    } else if (
      key === 'cloud_remote' ||
      key === 'rclone_bin' ||
      key === 'rclone_config' ||
      key === 'bwlimit'
    ) {
      nextDraft = { ...draft, [key]: String(defVal) };
    } else {
      nextDraft = { ...draft, [key]: String(defVal) };
    }

    draft = nextDraft;
    modes = nextModes;
  }

  function buildOverridesPayload(): RecordingSettingsOverrides {
    const out: RecordingSettingsOverrides = {};
    for (const key of ALL_KEYS) {
      if (modes[key] !== 'override') continue;
      if (key === 'enabled' || key === 'cloud_enabled' || key === 'keep_local') {
        out[key] = draft[key];
      } else if (key === 'rclone_bin') {
        out.rclone_bin = draft.rclone_bin.trim() || 'rclone';
      } else if (key === 'cloud_remote' || key === 'rclone_config' || key === 'bwlimit') {
        out[key] = draft[key].trim();
      } else {
        out[key] = Number.parseInt(draft[key].trim(), 10);
      }
    }
    return out;
  }

  async function loadSettings(options: { preserveDraft?: boolean; silent?: boolean } = {}) {
    const { preserveDraft = false, silent = false } = options;
    const seq = ++requestSeq;
    if (!silent) {
      loading = true;
    }
    try {
      const view = await api.getRecordingSettings();
      if (destroyed || seq !== requestSeq) return;
      applyView(view, preserveDraft);
      loaded = true;
      loadError = null;
    } catch (err) {
      if (destroyed || seq !== requestSeq) return;
      if (err instanceof ApiError && err.status === 401) return;
      loadError = err instanceof Error ? err.message : t('settings.errLoad');
    } finally {
      if (!destroyed && seq === requestSeq) {
        loading = false;
      }
    }
  }

  async function handleSave(event: SubmitEvent) {
    event.preventDefault();
    if (!loaded || formBusy) return;
    if (hasValidationErrors) {
      saveError = t('settings.actions.validationBlocked');
      return;
    }
    if (!isDirty) return;

    saving = true;
    saveError = null;
    testResult = null;
    testHttpError = null;
    try {
      const payload = buildOverridesPayload();
      const updated = await api.updateRecordingSettings(payload);
      if (destroyed) return;
      applyView(updated);
      toast.success(t('settings.actions.saveSuccess'));
    } catch (err) {
      if (destroyed) return;
      if (err instanceof ApiError && err.status === 401) return;
      const msg = err instanceof Error && err.message ? err.message : t('settings.actions.saveFailed');
      saveError = msg;
      toast.error(msg);
    } finally {
      if (!destroyed) {
        saving = false;
      }
    }
  }

  async function handleConfirmResetAll() {
    if (!loaded || formBusy) return;
    resetting = true;
    saveError = null;
    testResult = null;
    testHttpError = null;
    try {
      const updated = await api.updateRecordingSettings({});
      if (destroyed) return;
      applyView(updated);
      resetConfirmOpen = false;
      toast.success(t('settings.actions.resetSuccess'));
    } catch (err) {
      if (destroyed) return;
      if (err instanceof ApiError && err.status === 401) return;
      const msg =
        err instanceof Error && err.message ? err.message : t('settings.actions.resetFailed');
      saveError = msg;
      toast.error(msg);
      resetConfirmOpen = false;
    } finally {
      if (!destroyed) {
        resetting = false;
      }
    }
  }

  async function handleTestDestination() {
    if (!canTest) return;
    testing = true;
    testResult = null;
    testHttpError = null;
    try {
      const res = await api.testRecordingDestination();
      if (destroyed) return;
      testResult = res;
    } catch (err) {
      if (destroyed) return;
      if (err instanceof ApiError && err.status === 401) return;
      testHttpError =
        err instanceof Error && err.message ? err.message : t('settings.test.failedGeneric');
    } finally {
      if (!destroyed) {
        testing = false;
      }
    }
  }

  async function handleConfirmWriteConfig() {
    if (!canWriteConfig) return;
    writingConfig = true;
    configWriteError = null;
    lastConfigWrite = null;
    try {
      const res = await api.writeRcloneConfig(rcloneConfigContent);
      if (destroyed) return;
      rcloneConfigContent = '';
      lastConfigWrite = { path: res.path, bytes: res.bytes };
      configWriteConfirmOpen = false;
      toast.success(
        t('settings.rcloneConfig.writeSuccess', {
          path: res.path,
          bytes: res.bytes.toLocaleString('en-US')
        })
      );
      void loadSettings({ preserveDraft: true, silent: true });
    } catch (err) {
      if (destroyed) return;
      if (err instanceof ApiError && err.status === 401) return;
      const msg =
        err instanceof Error && err.message ? err.message : t('settings.rcloneConfig.writeFailed');
      configWriteError = msg;
      toast.error(msg);
      configWriteConfirmOpen = false;
    } finally {
      if (!destroyed) {
        writingConfig = false;
      }
    }
  }

  function handleWizardConfigured(view: RecordingSettingsView) {
    applyView(view, false);
    saveError = null;
    testResult = null;
    testHttpError = null;
    configWriteError = null;
    lastConfigWrite = null;
    wizardOpen = false;
  }

  function describedBy(id: string, hasError: boolean, hasHelp = true): string | undefined {
    const ids: string[] = [];
    if (hasError) ids.push(`${id}-error`);
    if (hasHelp) ids.push(`${id}-help`);
    return ids.length > 0 ? ids.join(' ') : undefined;
  }

  onMount(() => {
    void loadSettings();
    return () => {
      destroyed = true;
    };
  });
</script>

{#snippet fieldHeader(key: FieldKey, label: string, inputId: string)}
  {const overridden = $derived(modes[key] === 'override')}
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div class="flex min-w-0 flex-wrap items-center gap-2">
      <label for={inputId} class="text-sm font-medium text-zinc-200">
        {label}
      </label>
      <span
        class={`inline-flex shrink-0 items-center rounded-full border px-2 py-0.5 text-[10px] font-medium whitespace-nowrap ${
          overridden
            ? 'border-sky-500/35 bg-sky-500/12 text-sky-300'
            : 'border-white/10 bg-zinc-800/80 text-zinc-400'
        }`}
      >
        {overridden ? t('settings.badge.override') : t('settings.badge.inherit')}
      </span>
    </div>

    {#if overridden}
      <button
        type="button"
        disabled={formBusy}
        onclick={() => resetFieldToEnv(key)}
        title={t('settings.resetToEnv')}
        aria-label={t('settings.resetFieldAria', { field: label })}
        class="inline-flex min-h-[28px] shrink-0 cursor-pointer items-center gap-1 rounded-lg border border-white/10 bg-zinc-900 px-2 text-[11px] font-medium text-zinc-300 transition-colors hover:border-white/20 hover:bg-zinc-800 hover:text-zinc-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-50 max-sm:min-h-[40px] max-sm:px-3"
      >
        <Icon name="rotate-ccw" size={12} />
        <span>{t('settings.resetToEnv')}</span>
      </button>
    {/if}
  </div>
{/snippet}

{#snippet numericField(key: NumericFieldKey)}
  {const spec = $derived(NUMERIC_SPECS[key])}
  {const id = $derived(`rec-${key}`)}
  {const err = $derived(fieldErrors[key])}
  {const overridden = $derived(modes[key] === 'override')}
  <div class="space-y-1.5">
    {@render fieldHeader(key, t(spec.labelKey), id)}
    <input
      {id}
      type="text"
      inputmode="numeric"
      autocomplete="off"
      disabled={formBusy}
      value={draft[key]}
      oninput={(e) => setNumericField(key, e.currentTarget.value)}
      placeholder={formatDefaultValue(key)}
      aria-invalid={err ? 'true' : undefined}
      aria-describedby={describedBy(id, Boolean(err), true)}
      class={`font-mono-num block min-h-[42px] w-full rounded-xl border bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:outline-none focus:ring-2 disabled:cursor-not-allowed disabled:opacity-55 ${
        err
          ? 'border-rose-500/60 focus:border-rose-400 focus:ring-rose-400/25'
          : 'border-white/12 focus:border-emerald-400/60 focus:ring-emerald-400/25'
      }`}
    />
    {#if err}
      <p id={`${id}-error`} role="alert" class="text-xs text-rose-300">
        {err}
      </p>
    {/if}
    <p id={`${id}-help`} class="text-xs leading-relaxed text-zinc-400">
      {t(spec.helpKey)}{#if !overridden}<span class="ml-1.5 text-zinc-500">· {t('settings.envDefaultHint', { value: formatDefaultValue(key) })}</span>{/if}
    </p>
  </div>
{/snippet}

<div class="space-y-6">
  <!-- Header -->
  <div class="flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between">
    <div class="min-w-0">
      <h1 class="text-2xl font-semibold tracking-tight text-zinc-50">{t('settings.title')}</h1>
      <p class="mt-1 text-sm text-zinc-400">{t('settings.subtitle')}</p>
    </div>

    <div class="flex flex-wrap items-center gap-2 sm:shrink-0 sm:justify-end">
      {#if savedView}
        <span class="font-mono-num mr-1 text-xs text-zinc-400">
          {savedView.updated_at
            ? t('settings.lastSaved', { time: formatDateTime(savedView.updated_at) })
            : t('settings.neverSaved')}
        </span>
      {/if}

      <button
        type="button"
        onclick={() => void loadSettings()}
        disabled={loading || formBusy || writingConfig}
        class="inline-flex min-h-[38px] shrink-0 cursor-pointer items-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900/80 px-3.5 text-xs font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-50 max-sm:min-h-[40px]"
      >
        <Icon name={loading ? 'spinner' : 'refresh'} size={14} />
        <span>{t('common.refresh')}</span>
      </button>
    </div>
  </div>

  <!-- Load Error Banner -->
  {#if loadError}
    <div
      role="alert"
      class={`flex flex-wrap items-center justify-between gap-3 rounded-2xl border px-5 py-3.5 text-sm ${
        loaded
          ? 'border-amber-500/30 bg-amber-500/10 text-amber-200'
          : 'border-rose-500/30 bg-rose-500/10 text-rose-200'
      }`}
    >
      <div class="flex min-w-0 items-center gap-2.5">
        <Icon name="alert" size={18} class={loaded ? 'text-amber-400' : 'text-rose-400'} />
        <span class="min-w-0 break-words">
          {loadError}{#if loaded}<span class="ml-1.5 text-xs opacity-85">{t('settings.staleSuffix')}</span>{/if}
        </span>
      </div>
      <button
        type="button"
        onclick={() => void loadSettings()}
        class={`inline-flex min-h-[36px] shrink-0 cursor-pointer items-center gap-1.5 rounded-xl border px-3 text-xs font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 max-sm:min-h-[40px] ${
          loaded
            ? 'border-amber-400/30 bg-amber-500/15 text-amber-100 hover:bg-amber-500/25 focus-visible:ring-amber-400'
            : 'border-rose-400/30 bg-rose-500/15 text-rose-100 hover:bg-rose-500/25 focus-visible:ring-rose-400'
        }`}
      >
        <Icon name="refresh" size={14} />
        <span>{t('common.retry')}</span>
      </button>
    </div>
  {/if}

  {#if loading && !loaded}
    <!-- Loading Skeleton -->
    <div class="space-y-4">
      <div class="flex items-center gap-2 px-1 text-xs text-zinc-400">
        <Icon name="spinner" size={14} class="text-emerald-400" />
        <span>{t('settings.loading')}</span>
      </div>
      <Card padding="p-5 sm:p-6">
        <div class="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-4">
          {#each [1, 2, 3, 4] as n (n)}
            <div class="h-18 animate-pulse rounded-xl bg-zinc-900/80"></div>
          {/each}
        </div>
        <div class="mt-3 grid grid-cols-1 gap-3 lg:grid-cols-2">
          <div class="h-16 animate-pulse rounded-xl bg-zinc-900/80"></div>
          <div class="h-16 animate-pulse rounded-xl bg-zinc-900/80"></div>
        </div>
      </Card>
      <Card padding="p-5 sm:p-6">
        <div class="grid grid-cols-1 gap-5 lg:grid-cols-2">
          {#each [1, 2, 3, 4] as n (n)}
            <div class="h-16 animate-pulse rounded-xl bg-zinc-900/80"></div>
          {/each}
        </div>
      </Card>
    </div>
  {:else if loaded && savedView}
    {const status = $derived(savedView.status)}
    <!-- Section Heading -->
    <div class="flex items-center gap-2.5 px-0.5 pt-1">
      <div
        class="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl border border-emerald-500/25 bg-emerald-500/10 text-emerald-400"
      >
        <Icon name="video" size={18} />
      </div>
      <div class="min-w-0">
        <h2 class="text-base font-semibold tracking-tight text-zinc-50">
          {t('settings.sectionTitle')}
        </h2>
        <p class="text-xs text-zinc-400">{t('settings.sectionSubtitle')}</p>
      </div>
    </div>

    <!-- Status Overview Card -->
    <Card padding="p-5 sm:p-6" class="space-y-4">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <h3 class="text-sm font-semibold text-zinc-100">{t('settings.status.title')}</h3>
        <span
          class={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-[11px] font-medium ${
            isDirty
              ? 'border-amber-500/35 bg-amber-500/12 text-amber-200'
              : 'border-emerald-500/25 bg-emerald-500/10 text-emerald-300'
          }`}
        >
          <span
            class={`h-1.5 w-1.5 rounded-full ${isDirty ? 'bg-amber-400' : 'bg-emerald-400'}`}
            aria-hidden="true"
          ></span>
          <span>{isDirty ? t('settings.dirtyBadge') : t('settings.cleanBadge')}</span>
        </span>
      </div>

      <!-- Top status tiles -->
      <div class="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <!-- Recording active -->
        <div class="rounded-xl border border-white/8 bg-zinc-950/55 px-4 py-3">
          <div class="text-[11px] font-medium text-zinc-400">
            {t('settings.status.recordingLabel')}
          </div>
          <div class="mt-2">
            <span
              class={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-xs font-medium ${
                status.recording_active
                  ? 'border-emerald-500/30 bg-emerald-500/12 text-emerald-300'
                  : 'border-white/10 bg-zinc-800/70 text-zinc-300'
              }`}
            >
              <span class="relative inline-flex h-2 w-2 shrink-0 items-center justify-center" aria-hidden="true">
                {#if status.recording_active}
                  <span class="animate-live-ping absolute inline-flex h-full w-full rounded-full bg-emerald-400"></span>
                {/if}
                <span
                  class={`relative inline-flex h-1.5 w-1.5 rounded-full ${
                    status.recording_active ? 'bg-emerald-400' : 'bg-zinc-500'
                  }`}
                ></span>
              </span>
              <span>
                {status.recording_active
                  ? t('settings.status.recordingActive')
                  : t('settings.status.recordingInactive')}
              </span>
            </span>
          </div>
        </div>

        <!-- Cloud active -->
        <div class="rounded-xl border border-white/8 bg-zinc-950/55 px-4 py-3">
          <div class="text-[11px] font-medium text-zinc-400">
            {t('settings.status.cloudLabel')}
          </div>
          <div class="mt-2">
            <span
              class={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-xs font-medium ${
                status.cloud_active
                  ? 'border-sky-500/30 bg-sky-500/12 text-sky-300'
                  : 'border-white/10 bg-zinc-800/70 text-zinc-300'
              }`}
            >
              <span class="relative inline-flex h-2 w-2 shrink-0 items-center justify-center" aria-hidden="true">
                {#if status.cloud_active}
                  <span class="animate-live-ping absolute inline-flex h-full w-full rounded-full bg-sky-400"></span>
                {/if}
                <span
                  class={`relative inline-flex h-1.5 w-1.5 rounded-full ${
                    status.cloud_active ? 'bg-sky-400' : 'bg-zinc-500'
                  }`}
                ></span>
              </span>
              <span>
                {status.cloud_active
                  ? t('settings.status.cloudActive')
                  : t('settings.status.cloudInactive')}
              </span>
            </span>
          </div>
        </div>

        <!-- Record directory -->
        <div class="min-w-0 rounded-xl border border-white/8 bg-zinc-950/55 px-4 py-3">
          <div class="text-[11px] font-medium text-zinc-400">
            {t('settings.status.recordDirLabel')}
          </div>
          <div class="mt-1.5 flex min-w-0 items-center gap-1.5">
            <code
              class="font-mono-num min-w-0 flex-1 break-all text-xs text-zinc-200"
              title={status.record_dir || undefined}
            >
              {status.record_dir || t('common.notSet')}
            </code>
            {#if status.record_dir}
              <CopyButton
                value={status.record_dir}
                label={t('settings.status.recordDirCopyAria')}
                compact
                variant="ghost"
              />
            {/if}
          </div>
        </div>

        <!-- Updated at -->
        <div class="min-w-0 rounded-xl border border-white/8 bg-zinc-950/55 px-4 py-3">
          <div class="text-[11px] font-medium text-zinc-400">
            {t('settings.status.updatedAtLabel')}
          </div>
          <div class="font-mono-num mt-1.5 text-xs text-zinc-200">
            {savedView.updated_at ? formatDateTime(savedView.updated_at) : t('settings.neverSaved')}
          </div>
        </div>
      </div>

      <!-- rclone binary & config rows -->
      <div class="grid grid-cols-1 gap-3 lg:grid-cols-2">
        <!-- rclone binary -->
        <div class="min-w-0 space-y-2 rounded-xl border border-white/8 bg-zinc-950/55 px-4 py-3">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <span class="text-[11px] font-medium text-zinc-400">
              {t('settings.status.rcloneBinLabel')}
            </span>
            <span
              class={`inline-flex shrink-0 items-center gap-1 rounded-full border px-2 py-0.5 text-[10px] font-medium ${
                status.rclone_available
                  ? 'border-emerald-500/30 bg-emerald-500/12 text-emerald-300'
                  : showStrongRcloneWarning
                    ? 'border-rose-500/35 bg-rose-500/12 text-rose-300'
                    : 'border-amber-500/30 bg-amber-500/10 text-amber-200'
              }`}
            >
              <Icon name={status.rclone_available ? 'check' : 'alert'} size={11} />
              <span>
                {status.rclone_available
                  ? t('settings.status.rcloneFound')
                  : t('settings.status.rcloneMissing')}
              </span>
            </span>
          </div>
          <code class="font-mono-num block break-all text-xs text-zinc-200">
            {status.rclone_bin || 'rclone'}
          </code>
          {#if status.rclone_available && status.rclone_version}
            <div class="font-mono-num text-[11px] text-emerald-300/90 break-words">
              {status.rclone_version}
            </div>
          {:else if status.rclone_error}
            <div
              class={`text-[11px] break-words ${
                showStrongRcloneWarning ? 'text-rose-300' : 'text-zinc-400'
              }`}
            >
              {status.rclone_error}
            </div>
          {/if}
        </div>

        <!-- rclone config path -->
        <div class="min-w-0 space-y-2 rounded-xl border border-white/8 bg-zinc-950/55 px-4 py-3">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <span class="text-[11px] font-medium text-zinc-400">
              {t('settings.status.rcloneConfigLabel')}
            </span>
            {#if status.rclone_config}
              <div class="flex flex-wrap items-center gap-1.5">
                <span
                  class={`inline-flex shrink-0 items-center rounded-full border px-2 py-0.5 text-[10px] font-medium ${
                    status.rclone_config_exists
                      ? 'border-emerald-500/30 bg-emerald-500/12 text-emerald-300'
                      : 'border-white/10 bg-zinc-800/75 text-zinc-300'
                  }`}
                >
                  {status.rclone_config_exists
                    ? t('settings.status.configExists')
                    : t('settings.status.configMissing')}
                </span>
                <span
                  class={`inline-flex shrink-0 items-center rounded-full border px-2 py-0.5 text-[10px] font-medium ${
                    status.rclone_config_writable
                      ? 'border-emerald-500/30 bg-emerald-500/12 text-emerald-300'
                      : 'border-amber-500/30 bg-amber-500/12 text-amber-200'
                  }`}
                >
                  {status.rclone_config_writable
                    ? t('settings.status.configWritable')
                    : t('settings.status.configNotWritable')}
                </span>
              </div>
            {:else}
              <span
                class="inline-flex shrink-0 items-center rounded-full border border-white/10 bg-zinc-800/75 px-2 py-0.5 text-[10px] font-medium text-zinc-400"
              >
                {t('settings.status.configPathUnset')}
              </span>
            {/if}
          </div>
          <code class="font-mono-num block break-all text-xs text-zinc-200">
            {status.rclone_config || t('common.notSet')}
          </code>
        </div>
      </div>

      <!-- Strong warning banner when rclone unavailable and cloud enabled -->
      {#if showStrongRcloneWarning}
        <div
          role="alert"
          class="flex items-start gap-3 rounded-xl border border-rose-500/35 bg-rose-500/10 px-4 py-3 text-xs text-rose-100"
        >
          <Icon name="alert" size={17} class="mt-0.5 shrink-0 text-rose-400" />
          <div class="min-w-0 space-y-1">
            <div class="font-semibold text-rose-100">
              {t('settings.status.rcloneMissingCloudWarnTitle')}
            </div>
            <p class="leading-relaxed text-rose-200/95">
              {t('settings.status.rcloneMissingCloudWarnDesc')}
              {#if status.rclone_error}
                <span class="font-mono-num mt-1 block break-words text-rose-300">
                  {status.rclone_error}
                </span>
              {/if}
            </p>
          </div>
        </div>
      {/if}
    </Card>

    <!-- Settings Form -->
    <form onsubmit={handleSave} class="space-y-6" novalidate>
      <!-- Group 1: Local Recording -->
      <Card padding="p-5 sm:p-6" class="space-y-5">
        <div class="flex items-center gap-2.5 border-b border-white/8 pb-4">
          <div
            class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-white/10 bg-zinc-900 text-zinc-300"
          >
            <Icon name="server" size={16} />
          </div>
          <div class="min-w-0">
            <h3 class="text-sm font-semibold text-zinc-100">
              {t('settings.group.local.title')}
            </h3>
            <p class="text-xs text-zinc-400">{t('settings.group.local.subtitle')}</p>
          </div>
        </div>

        <!-- Master toggle: enabled -->
        <div
          class="flex flex-col gap-3 rounded-xl border border-white/8 bg-zinc-950/55 px-4 py-3.5 sm:flex-row sm:items-center sm:justify-between"
        >
          <div class="min-w-0 space-y-1">
            {@render fieldHeader('enabled', t('settings.field.enabled.label'), 'rec-enabled')}
            <p id="rec-enabled-help" class="text-xs leading-relaxed text-zinc-400">
              {t('settings.field.enabled.desc')}{#if modes.enabled === 'inherit'}<span class="ml-1.5 text-zinc-500">· {t('settings.envDefaultHint', { value: formatDefaultValue('enabled') })}</span>{/if}
            </p>
          </div>
          <div class="flex shrink-0 items-center gap-2.5">
            <Toggle
              id="rec-enabled"
              checked={draft.enabled}
              disabled={formBusy}
              label={t('settings.field.enabled.label')}
              ariaDescribedby="rec-enabled-help"
              onchange={(next) => setBooleanField('enabled', next)}
            />
            <span
              class={`min-w-[3.2rem] text-xs font-medium ${
                draft.enabled ? 'text-emerald-300' : 'text-zinc-400'
              }`}
            >
              {draft.enabled ? t('common.enabled') : t('common.disabled')}
            </span>
          </div>
        </div>

        <div class="grid grid-cols-1 gap-5 lg:grid-cols-2">
          {#each LOCAL_NUMERIC_KEYS as key (key)}
            {@render numericField(key)}
          {/each}
        </div>

        <!-- Segment default rule callout -->
        <div
          class="flex items-start gap-2.5 rounded-xl border border-sky-500/20 bg-sky-500/8 px-3.5 py-2.5 text-xs leading-relaxed text-sky-200/95"
        >
          <Icon name="info" size={15} class="mt-0.5 shrink-0 text-sky-400" />
          <p class="min-w-0">{t('settings.segment.cloudDefaultNote')}</p>
        </div>
      </Card>

      <!-- Group 2: Cloud Upload -->
      <Card padding="p-5 sm:p-6" class="space-y-5">
        <div class="flex items-center gap-2.5 border-b border-white/8 pb-4">
          <div
            class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-sky-500/25 bg-sky-500/10 text-sky-400"
          >
            <Icon name="cloud" size={16} />
          </div>
          <div class="min-w-0">
            <h3 class="text-sm font-semibold text-zinc-100">
              {t('settings.group.cloud.title')}
            </h3>
            <p class="text-xs text-zinc-400">{t('settings.group.cloud.subtitle')}</p>
          </div>
        </div>

        <!-- Toggle: cloud_enabled -->
        <div class="space-y-2 rounded-xl border border-white/8 bg-zinc-950/55 px-4 py-3.5">
          <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
            <div class="min-w-0 space-y-1">
              {@render fieldHeader(
                'cloud_enabled',
                t('settings.field.cloud_enabled.label'),
                'rec-cloud-enabled'
              )}
              <p id="rec-cloud-enabled-help" class="text-xs leading-relaxed text-zinc-400">
                {t('settings.field.cloud_enabled.desc')}{#if modes.cloud_enabled === 'inherit'}<span class="ml-1.5 text-zinc-500">· {t('settings.envDefaultHint', { value: formatDefaultValue('cloud_enabled') })}</span>{/if}
              </p>
              {#if !draft.enabled}
                <p class="text-xs text-amber-300/95">
                  {t('settings.field.cloud_enabled.requiresEnabledHint')}
                </p>
              {/if}
            </div>
            <div class="flex shrink-0 items-center gap-2.5">
              <Toggle
                id="rec-cloud-enabled"
                checked={draft.cloud_enabled}
                disabled={formBusy || (!draft.enabled && !draft.cloud_enabled)}
                label={t('settings.field.cloud_enabled.label')}
                ariaDescribedby={describedBy(
                  'rec-cloud-enabled',
                  Boolean(fieldErrors.cloud_enabled),
                  true
                )}
                onchange={(next) => setBooleanField('cloud_enabled', next)}
              />
              <span
                class={`min-w-[3.2rem] text-xs font-medium ${
                  draft.cloud_enabled ? 'text-emerald-300' : 'text-zinc-400'
                }`}
              >
                {draft.cloud_enabled ? t('common.enabled') : t('common.disabled')}
              </span>
            </div>
          </div>

          {#if fieldErrors.cloud_enabled}
            <p id="rec-cloud-enabled-error" role="alert" class="text-xs text-rose-300">
              {fieldErrors.cloud_enabled}
            </p>
          {/if}

          {#if enabledAutoTurnedOffCloud}
            <div
              role="status"
              class="flex items-start gap-2 rounded-lg border border-amber-500/25 bg-amber-500/10 px-3 py-2 text-xs text-amber-200"
            >
              <Icon name="info" size={14} class="mt-0.5 shrink-0 text-amber-400" />
              <span>{t('settings.field.cloud_enabled.autoDisabledNote')}</span>
            </div>
          {/if}
        </div>

        <div class="grid grid-cols-1 gap-5 lg:grid-cols-2">
          <!-- cloud_remote -->
          <div class="space-y-1.5 lg:col-span-2">
            {@render fieldHeader(
              'cloud_remote',
              t('settings.field.cloud_remote.label'),
              'rec-cloud-remote'
            )}
            <input
              id="rec-cloud-remote"
              type="text"
              autocomplete="off"
              autocapitalize="none"
              spellcheck="false"
              disabled={formBusy}
              value={draft.cloud_remote}
              oninput={(e) => setTextField('cloud_remote', e.currentTarget.value)}
              placeholder={modes.cloud_remote === 'inherit' && savedView.defaults.cloud_remote
                ? savedView.defaults.cloud_remote
                : t('settings.field.cloud_remote.placeholder')}
              aria-invalid={fieldErrors.cloud_remote ? 'true' : undefined}
              aria-describedby={describedBy('rec-cloud-remote', Boolean(fieldErrors.cloud_remote))}
              class={`font-mono-num block min-h-[42px] w-full rounded-xl border bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:font-sans placeholder:text-zinc-500 focus:outline-none focus:ring-2 disabled:cursor-not-allowed disabled:opacity-55 ${
                fieldErrors.cloud_remote
                  ? 'border-rose-500/60 focus:border-rose-400 focus:ring-rose-400/25'
                  : 'border-white/12 focus:border-emerald-400/60 focus:ring-emerald-400/25'
              }`}
            />
            {#if fieldErrors.cloud_remote}
              <p id="rec-cloud-remote-error" role="alert" class="text-xs text-rose-300">
                {fieldErrors.cloud_remote}
              </p>
            {/if}
            <p id="rec-cloud-remote-help" class="text-xs leading-relaxed text-zinc-400">
              {t('settings.field.cloud_remote.help')}{#if modes.cloud_remote === 'inherit'}<span class="ml-1.5 text-zinc-500">· {t('settings.envDefaultHint', { value: formatDefaultValue('cloud_remote') })}</span>{/if}
            </p>
          </div>

          <!-- rclone_bin -->
          <div class="space-y-1.5">
            {@render fieldHeader(
              'rclone_bin',
              t('settings.field.rclone_bin.label'),
              'rec-rclone-bin'
            )}
            <input
              id="rec-rclone-bin"
              type="text"
              autocomplete="off"
              autocapitalize="none"
              spellcheck="false"
              disabled={formBusy}
              value={draft.rclone_bin}
              oninput={(e) => setTextField('rclone_bin', e.currentTarget.value)}
              placeholder={modes.rclone_bin === 'inherit' && savedView.defaults.rclone_bin
                ? savedView.defaults.rclone_bin
                : t('settings.field.rclone_bin.placeholder')}
              aria-invalid={fieldErrors.rclone_bin ? 'true' : undefined}
              aria-describedby={describedBy('rec-rclone-bin', Boolean(fieldErrors.rclone_bin))}
              class={`font-mono-num block min-h-[42px] w-full rounded-xl border bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:outline-none focus:ring-2 disabled:cursor-not-allowed disabled:opacity-55 ${
                fieldErrors.rclone_bin
                  ? 'border-rose-500/60 focus:border-rose-400 focus:ring-rose-400/25'
                  : 'border-white/12 focus:border-emerald-400/60 focus:ring-emerald-400/25'
              }`}
            />
            {#if fieldErrors.rclone_bin}
              <p id="rec-rclone-bin-error" role="alert" class="text-xs text-rose-300">
                {fieldErrors.rclone_bin}
              </p>
            {/if}
            <p id="rec-rclone-bin-help" class="text-xs leading-relaxed text-zinc-400">
              {t('settings.field.rclone_bin.help')}{#if modes.rclone_bin === 'inherit'}<span class="ml-1.5 text-zinc-500">· {t('settings.envDefaultHint', { value: formatDefaultValue('rclone_bin') })}</span>{/if}
            </p>
          </div>

          <!-- rclone_config -->
          <div class="space-y-1.5">
            {@render fieldHeader(
              'rclone_config',
              t('settings.field.rclone_config.label'),
              'rec-rclone-config'
            )}
            <input
              id="rec-rclone-config"
              type="text"
              autocomplete="off"
              autocapitalize="none"
              spellcheck="false"
              disabled={formBusy}
              value={draft.rclone_config}
              oninput={(e) => setTextField('rclone_config', e.currentTarget.value)}
              placeholder={modes.rclone_config === 'inherit' && savedView.defaults.rclone_config
                ? savedView.defaults.rclone_config
                : t('settings.field.rclone_config.placeholder')}
              aria-invalid={fieldErrors.rclone_config ? 'true' : undefined}
              aria-describedby={describedBy('rec-rclone-config', Boolean(fieldErrors.rclone_config))}
              class={`font-mono-num block min-h-[42px] w-full rounded-xl border bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:outline-none focus:ring-2 disabled:cursor-not-allowed disabled:opacity-55 ${
                fieldErrors.rclone_config
                  ? 'border-rose-500/60 focus:border-rose-400 focus:ring-rose-400/25'
                  : 'border-white/12 focus:border-emerald-400/60 focus:ring-emerald-400/25'
              }`}
            />
            {#if fieldErrors.rclone_config}
              <p id="rec-rclone-config-error" role="alert" class="text-xs text-rose-300">
                {fieldErrors.rclone_config}
              </p>
            {/if}
            <p id="rec-rclone-config-help" class="text-xs leading-relaxed text-zinc-400">
              {t('settings.field.rclone_config.help')}{#if modes.rclone_config === 'inherit'}<span class="ml-1.5 text-zinc-500">· {t('settings.envDefaultHint', { value: formatDefaultValue('rclone_config') })}</span>{/if}
            </p>
          </div>

          <!-- Numeric fields: concurrency, max_attempts -->
          {#each CLOUD_NUMERIC_KEYS as key (key)}
            {@render numericField(key)}
          {/each}

          <!-- bwlimit -->
          <div class="space-y-1.5 lg:col-span-2">
            {@render fieldHeader('bwlimit', t('settings.field.bwlimit.label'), 'rec-bwlimit')}
            <input
              id="rec-bwlimit"
              type="text"
              autocomplete="off"
              autocapitalize="none"
              spellcheck="false"
              disabled={formBusy}
              value={draft.bwlimit}
              oninput={(e) => setTextField('bwlimit', e.currentTarget.value)}
              placeholder={modes.bwlimit === 'inherit' && savedView.defaults.bwlimit
                ? savedView.defaults.bwlimit
                : t('settings.field.bwlimit.placeholder')}
              aria-invalid={fieldErrors.bwlimit ? 'true' : undefined}
              aria-describedby={describedBy('rec-bwlimit', Boolean(fieldErrors.bwlimit))}
              class={`font-mono-num block min-h-[42px] w-full rounded-xl border bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:font-sans placeholder:text-zinc-500 focus:outline-none focus:ring-2 disabled:cursor-not-allowed disabled:opacity-55 ${
                fieldErrors.bwlimit
                  ? 'border-rose-500/60 focus:border-rose-400 focus:ring-rose-400/25'
                  : 'border-white/12 focus:border-emerald-400/60 focus:ring-emerald-400/25'
              }`}
            />
            {#if fieldErrors.bwlimit}
              <p id="rec-bwlimit-error" role="alert" class="text-xs text-rose-300">
                {fieldErrors.bwlimit}
              </p>
            {/if}
            <p id="rec-bwlimit-help" class="text-xs leading-relaxed text-zinc-400">
              {t('settings.field.bwlimit.help')}{#if modes.bwlimit === 'inherit'}<span class="ml-1.5 text-zinc-500">· {t('settings.envDefaultHint', { value: formatDefaultValue('bwlimit') })}</span>{/if}
            </p>
          </div>
        </div>

        <!-- Toggle: keep_local -->
        <div
          class="flex flex-col gap-3 rounded-xl border border-white/8 bg-zinc-950/55 px-4 py-3.5 sm:flex-row sm:items-center sm:justify-between"
        >
          <div class="min-w-0 space-y-1">
            {@render fieldHeader('keep_local', t('settings.field.keep_local.label'), 'rec-keep-local')}
            <p id="rec-keep-local-help" class="text-xs leading-relaxed text-zinc-400">
              {t('settings.field.keep_local.desc')}{#if modes.keep_local === 'inherit'}<span class="ml-1.5 text-zinc-500">· {t('settings.envDefaultHint', { value: formatDefaultValue('keep_local') })}</span>{/if}
            </p>
          </div>
          <div class="flex shrink-0 items-center gap-2.5">
            <Toggle
              id="rec-keep-local"
              checked={draft.keep_local}
              disabled={formBusy}
              label={t('settings.field.keep_local.label')}
              ariaDescribedby="rec-keep-local-help"
              onchange={(next) => setBooleanField('keep_local', next)}
            />
            <span
              class={`min-w-[3.2rem] text-xs font-medium ${
                draft.keep_local ? 'text-emerald-300' : 'text-zinc-400'
              }`}
            >
              {draft.keep_local ? t('common.enabled') : t('common.disabled')}
            </span>
          </div>
        </div>
      </Card>

      <!-- Action Bar Card -->
      <Card padding="p-5 sm:p-6" class="space-y-4">
        {#if saveError}
          <div
            role="alert"
            class="flex items-start gap-2.5 rounded-xl border border-rose-500/35 bg-rose-500/10 px-4 py-3 text-xs text-rose-200"
          >
            <Icon name="alert" size={16} class="mt-0.5 shrink-0 text-rose-400" />
            <span class="min-w-0 break-words">{saveError}</span>
          </div>
        {/if}

        <div
          role="group"
          aria-label={t('settings.actions.aria')}
          class="flex flex-col gap-4 lg:flex-row lg:items-center lg:justify-between"
        >
          <div class="min-w-0 space-y-1 text-xs text-zinc-400">
            <div class="font-medium text-zinc-200">
              {#if draftOverrideCount > 0}
                {tPlural(
                  draftOverrideCount,
                  'settings.actions.overrideSummary_one',
                  'settings.actions.overrideSummary_other'
                )}
              {:else}
                {t('settings.actions.noOverrides')}
              {/if}
            </div>
            {#if hasValidationErrors}
              <p class="text-rose-300">{t('settings.actions.validationBlocked')}</p>
            {:else if isDirty}
              <p class="text-amber-300/95">{t('settings.test.unsavedHint')}</p>
            {:else if savedRemote === ''}
              <p>{t('settings.test.noRemoteHint')}</p>
            {:else}
              <p>{t('settings.test.timeoutHint')}</p>
            {/if}
          </div>

          <div class="flex flex-col gap-2 sm:flex-row sm:flex-wrap sm:items-center sm:justify-end">
            <button
              type="button"
              disabled={!canTest}
              onclick={() => void handleTestDestination()}
              class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-2 rounded-xl border border-white/12 bg-zinc-900 px-4 text-sm font-medium whitespace-nowrap text-zinc-100 transition-colors hover:border-white/25 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-50"
            >
              <Icon name={testing ? 'spinner' : 'send'} size={15} />
              <span>{testing ? t('settings.test.testing') : t('settings.test.btn')}</span>
            </button>

            <button
              type="button"
              disabled={!canReset}
              onclick={() => (resetConfirmOpen = true)}
              class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-2 rounded-xl border border-amber-500/30 bg-amber-500/10 px-4 text-sm font-medium whitespace-nowrap text-amber-200 transition-colors hover:border-amber-400/45 hover:bg-amber-500/18 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-amber-400/70 disabled:cursor-not-allowed disabled:opacity-45"
            >
              <Icon name={resetting ? 'spinner' : 'rotate-ccw'} size={15} />
              <span>{resetting ? t('settings.actions.resetting') : t('settings.actions.reset')}</span>
            </button>

            <button
              type="submit"
              disabled={!canSave}
              class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-2 rounded-xl bg-emerald-500 px-5 text-sm font-semibold whitespace-nowrap text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:cursor-not-allowed disabled:opacity-50"
            >
              {#if saving}
                <Icon name="spinner" size={15} />
              {/if}
              <span>{saving ? t('settings.actions.saving') : t('settings.actions.save')}</span>
            </button>
          </div>
        </div>

        <!-- Inline test result -->
        {#if testResult}
          {#if testResult.ok}
            <div
              role="status"
              class="flex items-start gap-2.5 rounded-xl border border-emerald-500/30 bg-emerald-500/10 px-4 py-3 text-xs text-emerald-100"
            >
              <Icon name="check" size={16} class="mt-0.5 shrink-0 text-emerald-400" />
              <div class="min-w-0 space-y-1">
                <div class="font-semibold text-emerald-200">
                  {t('settings.test.successTitle')}
                </div>
                <p class="font-mono-num break-words text-emerald-100/90 whitespace-pre-wrap">
                  {testResult.message || t('settings.test.defaultSuccess')}
                </p>
              </div>
            </div>
          {:else}
            <div
              role="alert"
              class="flex items-start gap-2.5 rounded-xl border border-rose-500/35 bg-rose-500/10 px-4 py-3 text-xs text-rose-100"
            >
              <Icon name="alert" size={16} class="mt-0.5 shrink-0 text-rose-400" />
              <div class="min-w-0 space-y-1">
                <div class="font-semibold text-rose-200">
                  {t('settings.test.failedTitle')}
                </div>
                <p class="font-mono-num break-words text-rose-200/95 whitespace-pre-wrap">
                  {testResult.error || t('settings.test.failedGeneric')}
                </p>
              </div>
            </div>
          {/if}
        {:else if testHttpError}
          <div
            role="alert"
            class="flex items-start gap-2.5 rounded-xl border border-amber-500/35 bg-amber-500/10 px-4 py-3 text-xs text-amber-100"
          >
            <Icon name="alert" size={16} class="mt-0.5 shrink-0 text-amber-400" />
            <div class="min-w-0 space-y-1">
              <div class="font-semibold text-amber-200">
                {t('settings.test.failedTitle')}
              </div>
              <p class="break-words text-amber-100/90">{testHttpError}</p>
            </div>
          </div>
        {/if}
      </Card>
    </form>

    <!-- Write-only rclone.conf Card -->
    <Card padding="p-5 sm:p-6" class="space-y-4">
      <div class="flex flex-wrap items-start justify-between gap-3 border-b border-white/8 pb-4">
        <div class="flex min-w-0 items-center gap-2.5">
          <div
            class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-amber-500/25 bg-amber-500/10 text-amber-400"
          >
            <Icon name="lock" size={16} />
          </div>
          <div class="min-w-0">
            <div class="flex flex-wrap items-center gap-2">
              <h3 class="text-sm font-semibold text-zinc-100">
                {t('settings.rcloneConfig.title')}
              </h3>
              <span
                class="inline-flex shrink-0 items-center rounded-full border border-amber-500/30 bg-amber-500/10 px-2 py-0.5 text-[10px] font-medium text-amber-300"
              >
                {t('settings.rcloneConfig.writeOnlyBadge')}
              </span>
            </div>
            <p class="mt-0.5 text-xs text-zinc-400">
              {t('settings.rcloneConfig.subtitle')}
            </p>
          </div>
        </div>

        <button
          type="button"
          disabled={loading || formBusy || writingConfig}
          onclick={() => (wizardOpen = true)}
          class="inline-flex min-h-[38px] shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-emerald-500/35 bg-emerald-500/12 px-3.5 text-xs font-semibold whitespace-nowrap text-emerald-200 transition-colors hover:border-emerald-400/50 hover:bg-emerald-500/20 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-50 max-sm:min-h-[40px] max-sm:w-full"
        >
          <Icon name="sparkles" size={14} />
          <span>{t('settings.rcloneConfig.wizardBtn')}</span>
        </button>
      </div>

      <!-- Target path display -->
      <div class="space-y-2 rounded-xl border border-white/8 bg-zinc-950/55 px-4 py-3">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <span class="text-[11px] font-medium text-zinc-400">
            {t('settings.rcloneConfig.pathLabel')}
          </span>
          {#if savedConfigPath}
            <div class="flex flex-wrap items-center gap-1.5">
              <span
                class={`inline-flex shrink-0 items-center rounded-full border px-2 py-0.5 text-[10px] font-medium ${
                  status.rclone_config_exists
                    ? 'border-emerald-500/30 bg-emerald-500/12 text-emerald-300'
                    : 'border-white/10 bg-zinc-800/75 text-zinc-300'
                }`}
              >
                {status.rclone_config_exists
                  ? t('settings.status.configExists')
                  : t('settings.status.configMissing')}
              </span>
              <span
                class={`inline-flex shrink-0 items-center rounded-full border px-2 py-0.5 text-[10px] font-medium ${
                  status.rclone_config_writable
                    ? 'border-emerald-500/30 bg-emerald-500/12 text-emerald-300'
                    : 'border-amber-500/30 bg-amber-500/12 text-amber-200'
                }`}
              >
                {status.rclone_config_writable
                  ? t('settings.status.configWritable')
                  : t('settings.status.configNotWritable')}
              </span>
            </div>
          {/if}
        </div>
        <code class="font-mono-num block break-all text-xs text-zinc-200">
          {savedConfigPath || t('settings.status.configPathUnset')}
        </code>
        {#if isConfigPathDirty}
          <p class="text-[11px] text-amber-300/95">
            {t('settings.rcloneConfig.unsavedPathNote')}
          </p>
        {/if}
      </div>

      <!-- Path warnings -->
      {#if !savedConfigPath}
        <div
          role="alert"
          class="flex flex-wrap items-start justify-between gap-2.5 rounded-xl border border-amber-500/30 bg-amber-500/10 px-4 py-3 text-xs text-amber-200"
        >
          <div class="flex min-w-0 flex-1 items-start gap-2.5">
            <Icon name="alert" size={16} class="mt-0.5 shrink-0 text-amber-400" />
            <span class="min-w-0 leading-relaxed">{t('settings.rcloneConfig.pathEmptyWarn')}</span>
          </div>
          <button
            type="button"
            disabled={loading || formBusy || writingConfig}
            onclick={() => (wizardOpen = true)}
            class="inline-flex min-h-[32px] shrink-0 cursor-pointer items-center gap-1 rounded-lg border border-amber-400/35 bg-amber-500/15 px-2.5 text-[11px] font-semibold whitespace-nowrap text-amber-100 transition-colors hover:bg-amber-500/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-amber-400/70 disabled:cursor-not-allowed disabled:opacity-50 max-sm:min-h-[40px]"
          >
            <Icon name="sparkles" size={12} />
            <span>{t('settings.rcloneConfig.wizardInlineHint')}</span>
          </button>
        </div>
      {:else if !savedConfigPathValid}
        <div
          role="alert"
          class="flex items-start gap-2.5 rounded-xl border border-amber-500/30 bg-amber-500/10 px-4 py-3 text-xs text-amber-200"
        >
          <Icon name="alert" size={16} class="mt-0.5 shrink-0 text-amber-400" />
          <span class="min-w-0 leading-relaxed">{t('settings.rcloneConfig.pathInvalidWarn')}</span>
        </div>
      {:else if !status.rclone_config_writable}
        <div
          role="status"
          class="flex items-start gap-2.5 rounded-xl border border-amber-500/30 bg-amber-500/10 px-4 py-3 text-xs text-amber-200"
        >
          <Icon name="alert" size={16} class="mt-0.5 shrink-0 text-amber-400" />
          <span class="min-w-0 leading-relaxed">
            {t('settings.rcloneConfig.pathNotWritableWarn')}
          </span>
        </div>
      {/if}

      <!-- Content textarea -->
      <div class="space-y-1.5">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <label for="rclone-config-content" class="text-sm font-medium text-zinc-200">
            {t('settings.rcloneConfig.contentLabel')}
          </label>
          <span
            class={`font-mono-num text-[11px] ${
              rcloneConfigTooLarge ? 'text-rose-300' : 'text-zinc-500'
            }`}
          >
            {t('settings.rcloneConfig.sizeCounter', {
              bytes: formatBytes(rcloneConfigBytes),
              max: '256 KiB'
            })}
          </span>
        </div>

        <textarea
          id="rclone-config-content"
          rows="8"
          autocomplete="off"
          autocapitalize="none"
          spellcheck="false"
          disabled={writingConfig}
          bind:value={rcloneConfigContent}
          placeholder={t('settings.rcloneConfig.contentPlaceholder')}
          aria-invalid={rcloneConfigTooLarge || rcloneConfigHasNul ? 'true' : undefined}
          aria-describedby={describedBy(
            'rclone-config-content',
            rcloneConfigTooLarge || rcloneConfigHasNul,
            true
          )}
          class={`block min-h-[180px] w-full resize-y rounded-xl border bg-zinc-950/85 px-3.5 py-3 font-mono text-xs leading-relaxed text-zinc-100 placeholder:text-zinc-500 focus:outline-none focus:ring-2 disabled:cursor-not-allowed disabled:opacity-55 ${
            rcloneConfigTooLarge || rcloneConfigHasNul
              ? 'border-rose-500/60 focus:border-rose-400 focus:ring-rose-400/25'
              : 'border-white/12 focus:border-emerald-400/60 focus:ring-emerald-400/25'
          }`}
        ></textarea>

        {#if rcloneConfigTooLarge || rcloneConfigHasNul}
          <p id="rclone-config-content-error" role="alert" class="text-xs text-rose-300">
            {rcloneConfigHasNul
              ? t('settings.rcloneConfig.errNulByte')
              : t('settings.rcloneConfig.errTooLarge')}
          </p>
        {/if}

        <div id="rclone-config-content-help" class="space-y-1 text-xs leading-relaxed text-zinc-400">
          <p>{t('settings.rcloneConfig.securityNote')}</p>
          <p class="text-zinc-500">{t('settings.rcloneConfig.parentDirHint')}</p>
        </div>
      </div>

      {#if configWriteError}
        <div
          role="alert"
          class="flex items-start gap-2.5 rounded-xl border border-rose-500/35 bg-rose-500/10 px-4 py-3 text-xs text-rose-200"
        >
          <Icon name="alert" size={16} class="mt-0.5 shrink-0 text-rose-400" />
          <span class="min-w-0 break-words whitespace-pre-wrap">{configWriteError}</span>
        </div>
      {/if}

      {#if lastConfigWrite}
        <div
          role="status"
          class="flex items-start gap-2.5 rounded-xl border border-emerald-500/30 bg-emerald-500/10 px-4 py-3 text-xs text-emerald-100"
        >
          <Icon name="check" size={16} class="mt-0.5 shrink-0 text-emerald-400" />
          <span class="font-mono-num min-w-0 break-all">
            {t('settings.rcloneConfig.writeSuccess', {
              path: lastConfigWrite.path,
              bytes: lastConfigWrite.bytes.toLocaleString('en-US')
            })}
          </span>
        </div>
      {/if}

      <div class="flex flex-wrap items-center justify-end gap-2 pt-1">
        <button
          type="button"
          disabled={!canWriteConfig}
          onclick={() => (configWriteConfirmOpen = true)}
          class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-2 rounded-xl border border-amber-500/35 bg-amber-500/15 px-4 text-sm font-semibold whitespace-nowrap text-amber-100 transition-colors hover:border-amber-400/50 hover:bg-amber-500/24 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-amber-400/70 disabled:cursor-not-allowed disabled:opacity-45 max-sm:w-full"
        >
          <Icon name={writingConfig ? 'spinner' : 'upload'} size={15} />
          <span>
            {writingConfig
              ? t('settings.rcloneConfig.writingBtn')
              : t('settings.rcloneConfig.writeBtn')}
          </span>
        </button>
      </div>
    </Card>
  {/if}
</div>

<!-- Reset All Confirm Dialog -->
<ConfirmDialog
  open={resetConfirmOpen}
  title={t('settings.actions.confirmResetTitle')}
  message={t('settings.actions.confirmResetMsg')}
  confirmLabel={t('settings.actions.confirmResetBtn')}
  tone="warning"
  busy={resetting}
  onconfirm={() => void handleConfirmResetAll()}
  oncancel={() => {
    if (!resetting) resetConfirmOpen = false;
  }}
/>

<!-- Overwrite rclone.conf Confirm Dialog -->
<ConfirmDialog
  open={configWriteConfirmOpen}
  title={t('settings.rcloneConfig.confirmTitle')}
  message={t('settings.rcloneConfig.confirmMsg', { path: savedConfigPath })}
  confirmLabel={t('settings.rcloneConfig.confirmBtn')}
  tone="warning"
  busy={writingConfig}
  onconfirm={() => void handleConfirmWriteConfig()}
  oncancel={() => {
    if (!writingConfig) configWriteConfirmOpen = false;
  }}
/>

<!-- rclone Setup Wizard -->
{#if savedView}
  <RcloneWizard
    open={wizardOpen}
    settings={savedView.settings}
    onclose={() => (wizardOpen = false)}
    onconfigured={handleWizardConfigured}
  />
{/if}
