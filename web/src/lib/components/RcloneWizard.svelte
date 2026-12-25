<script lang="ts">
  import { tick, untrack } from 'svelte';
  import { api, ApiError } from '../api';
  import { t, type MessageKey } from '../i18n/index.svelte';
  import { toast } from '../stores/toast.svelte';
  import type {
    RcloneRemoteProvider,
    RcloneRemoteSpec,
    RcloneRemoteTestResult,
    RecordingSettings,
    RecordingSettingsView
  } from '../types';
  import CopyButton from './CopyButton.svelte';
  import Icon, { type IconName } from './Icon.svelte';
  import Modal from './Modal.svelte';
  import Toggle from './Toggle.svelte';

  type WizardStep = 1 | 2 | 3;
  type AuthKind = 'oauth' | 'keys' | 'credentials' | 'none';
  type PathKind = 'folder' | 'bucket' | 'local';
  type DriveTypeValue = '' | 'personal' | 'business';
  type VendorValue = '' | 'nextcloud' | 'owncloud' | 'sharepoint' | 'other';

  interface ProviderMeta {
    id: RcloneRemoteProvider;
    titleKey: MessageKey;
    subtitleKey: MessageKey;
    auth: AuthKind;
    defaultRemoteName: string;
    needsConfig: boolean;
    pathKind: PathKind;
    icon: IconName;
    authorizeType?: 'drive' | 'onedrive' | 'dropbox';
  }

  interface ProviderFormOptions {
    token: string;
    client_id: string;
    client_secret: string;
    drive_type: DriveTypeValue;
    access_key_id: string;
    secret_access_key: string;
    region: string;
    endpoint: string;
    force_path_style: boolean;
    url: string;
    vendor: VendorValue;
    user: string;
    pass: string;
  }

  type FieldErrorMap = Partial<Record<string, string>>;

  const CONTROL_CHAR_RE = /[\u0000-\u001f\u007f-\u009f]/;
  const REMOTE_NAME_ALLOWED_RE = /^[\p{L}\p{N}_\-+.@ ]+$/u;
  const WINDOWS_ABS_RE = /^[A-Za-z]:[\\/]/;
  const textEncoder = new TextEncoder();

  const PROVIDERS: readonly ProviderMeta[] = [
    {
      id: 'gdrive',
      titleKey: 'rcloneWizard.provider.gdrive.title',
      subtitleKey: 'rcloneWizard.provider.gdrive.subtitle',
      auth: 'oauth',
      defaultRemoteName: 'gdrive',
      needsConfig: true,
      pathKind: 'folder',
      icon: 'cloud',
      authorizeType: 'drive'
    },
    {
      id: 'onedrive',
      titleKey: 'rcloneWizard.provider.onedrive.title',
      subtitleKey: 'rcloneWizard.provider.onedrive.subtitle',
      auth: 'oauth',
      defaultRemoteName: 'onedrive',
      needsConfig: true,
      pathKind: 'folder',
      icon: 'cloud',
      authorizeType: 'onedrive'
    },
    {
      id: 'dropbox',
      titleKey: 'rcloneWizard.provider.dropbox.title',
      subtitleKey: 'rcloneWizard.provider.dropbox.subtitle',
      auth: 'oauth',
      defaultRemoteName: 'dropbox',
      needsConfig: true,
      pathKind: 'folder',
      icon: 'cloud',
      authorizeType: 'dropbox'
    },
    {
      id: 's3',
      titleKey: 'rcloneWizard.provider.s3.title',
      subtitleKey: 'rcloneWizard.provider.s3.subtitle',
      auth: 'keys',
      defaultRemoteName: 's3',
      needsConfig: true,
      pathKind: 'bucket',
      icon: 'server'
    },
    {
      id: 'r2',
      titleKey: 'rcloneWizard.provider.r2.title',
      subtitleKey: 'rcloneWizard.provider.r2.subtitle',
      auth: 'keys',
      defaultRemoteName: 'r2',
      needsConfig: true,
      pathKind: 'bucket',
      icon: 'server'
    },
    {
      id: 's3compat',
      titleKey: 'rcloneWizard.provider.s3compat.title',
      subtitleKey: 'rcloneWizard.provider.s3compat.subtitle',
      auth: 'keys',
      defaultRemoteName: 's3compat',
      needsConfig: true,
      pathKind: 'bucket',
      icon: 'server'
    },
    {
      id: 'webdav',
      titleKey: 'rcloneWizard.provider.webdav.title',
      subtitleKey: 'rcloneWizard.provider.webdav.subtitle',
      auth: 'credentials',
      defaultRemoteName: 'webdav',
      needsConfig: true,
      pathKind: 'folder',
      icon: 'globe'
    },
    {
      id: 'local',
      titleKey: 'rcloneWizard.provider.local.title',
      subtitleKey: 'rcloneWizard.provider.local.subtitle',
      auth: 'none',
      defaultRemoteName: '',
      needsConfig: false,
      pathKind: 'local',
      icon: 'download'
    }
  ];

  const DEFAULT_REMOTE_NAMES = new Set(
    PROVIDERS.map((p) => p.defaultRemoteName).filter((n) => n !== '')
  );

  const AUTH_BADGE_META: Readonly<Record<AuthKind, { labelKey: MessageKey; cls: string }>> = {
    oauth: {
      labelKey: 'rcloneWizard.authBadge.oauth',
      cls: 'border-sky-500/30 bg-sky-500/12 text-sky-300'
    },
    keys: {
      labelKey: 'rcloneWizard.authBadge.keys',
      cls: 'border-amber-500/30 bg-amber-500/12 text-amber-300'
    },
    credentials: {
      labelKey: 'rcloneWizard.authBadge.credentials',
      cls: 'border-violet-500/30 bg-violet-500/12 text-violet-300'
    },
    none: {
      labelKey: 'rcloneWizard.authBadge.none',
      cls: 'border-emerald-500/30 bg-emerald-500/12 text-emerald-300'
    }
  };

  function emptyProviderOptions(): ProviderFormOptions {
    return {
      token: '',
      client_id: '',
      client_secret: '',
      drive_type: '',
      access_key_id: '',
      secret_access_key: '',
      region: '',
      endpoint: '',
      force_path_style: true,
      url: '',
      vendor: '',
      user: '',
      pass: ''
    };
  }

  function createEmptyOptionsMap(): Record<RcloneRemoteProvider, ProviderFormOptions> {
    return {
      gdrive: emptyProviderOptions(),
      onedrive: emptyProviderOptions(),
      dropbox: emptyProviderOptions(),
      s3: emptyProviderOptions(),
      r2: emptyProviderOptions(),
      s3compat: emptyProviderOptions(),
      webdav: emptyProviderOptions(),
      local: emptyProviderOptions()
    };
  }

  let {
    open,
    settings,
    onclose,
    onconfigured
  }: {
    open: boolean;
    settings: RecordingSettings;
    onclose: () => void;
    onconfigured: (view: RecordingSettingsView) => void;
  } = $props();

  let step = $state<WizardStep>(1);
  let selectedProvider = $state<RcloneRemoteProvider | null>(null);
  let remoteName = $state('');
  let remotePath = $state('');
  let localPath = $state('');
  let configPath = $state('');
  let optionsByProvider = $state<Record<RcloneRemoteProvider, ProviderFormOptions>>(
    createEmptyOptionsMap()
  );
  let revealSecrets = $state<Record<string, boolean>>({});
  let touched = $state<Record<string, boolean>>({});
  let showAllStep2Errors = $state(false);
  let enableCloud = $state(false);

  let testing = $state(false);
  let applying = $state(false);
  let testResult = $state<RcloneRemoteTestResult | null>(null);
  let testError = $state<string | null>(null);
  let testedFingerprint = $state<string | null>(null);
  let applyError = $state<string | null>(null);

  let sessionSeq = 0;
  let wasOpen = false;

  const busy = $derived(testing || applying);
  const canEnableCloud = $derived(settings.enabled);
  const effectiveEnableCloud = $derived(canEnableCloud && enableCloud);

  const providerMeta = $derived(
    selectedProvider ? (PROVIDERS.find((p) => p.id === selectedProvider) ?? null) : null
  );

  const currentOptions = $derived<ProviderFormOptions>(
    selectedProvider ? optionsByProvider[selectedProvider] : emptyProviderOptions()
  );

  function byteLength(value: string): number {
    return textEncoder.encode(value).byteLength;
  }

  function trimSlashes(value: string): string {
    return value.replace(/^\/+|\/+$/g, '');
  }

  function hasDotDotSegment(value: string): boolean {
    return value.split(/[/\\]/).some((seg) => seg === '..');
  }

  function isAbsPath(value: string): boolean {
    return value.startsWith('/') || WINDOWS_ABS_RE.test(value);
  }

  function validateRemoteName(raw: string): string | null {
    const name = raw.trim();
    if (!name) return t('rcloneWizard.validation.remoteNameRequired');
    if (byteLength(name) > 64) return t('rcloneWizard.validation.remoteNameMaxBytes');
    if (name.includes(',')) return t('rcloneWizard.validation.remoteNameNoComma');
    if (name.startsWith('-') || name.startsWith(' ') || name.endsWith(' ')) {
      return t('rcloneWizard.validation.remoteNameInvalidEdge');
    }
    if (!REMOTE_NAME_ALLOWED_RE.test(name)) {
      for (const ch of name) {
        if (!REMOTE_NAME_ALLOWED_RE.test(ch)) {
          return t('rcloneWizard.validation.remoteNameInvalidChar', { char: ch });
        }
      }
      return t('rcloneWizard.validation.remoteNameInvalidEdge');
    }
    return null;
  }

  function validateConfigPath(raw: string): string | null {
    const path = raw.trim();
    if (!path) return t('rcloneWizard.validation.configPathRequired');
    if (byteLength(path) > 1024) return t('rcloneWizard.validation.configPathMaxBytes');
    if (path.startsWith('-')) return t('rcloneWizard.validation.configPathNoLeadingDash');
    if (CONTROL_CHAR_RE.test(path)) return t('rcloneWizard.validation.configPathNoControl');
    if (!isAbsPath(path)) return t('rcloneWizard.validation.configPathMustBeAbs');
    if (hasDotDotSegment(path)) return t('rcloneWizard.validation.configPathNoDotDot');
    const parts = path.split(/[/\\]/);
    const base = (parts[parts.length - 1] ?? '').toLowerCase();
    if (!base.endsWith('.conf')) return t('rcloneWizard.validation.configPathMustEndConf');
    return null;
  }

  function validateLocalPath(raw: string): string | null {
    const dir = raw.trim();
    if (!dir) return t('rcloneWizard.validation.pathRequiredLocal');
    if (byteLength(dir) > 1024) {
      return t('rcloneWizard.validation.pathMaxBytes', { max: '1,024' });
    }
    if (dir.startsWith('-')) return t('rcloneWizard.validation.pathNoLeadingDash');
    if (CONTROL_CHAR_RE.test(dir)) return t('rcloneWizard.validation.pathNoControl');
    if (hasDotDotSegment(dir)) return t('rcloneWizard.validation.pathNoDotDot');
    if (!isAbsPath(dir)) return t('rcloneWizard.validation.pathMustBeAbsLocal');
    return null;
  }

  function validateRemoteDestPath(raw: string, required: boolean, nameForLength: string): string | null {
    const trimmed = raw.trim();
    if (required && !trimmed) return t('rcloneWizard.validation.pathRequiredBucket');
    const cleaned = trimSlashes(trimmed);
    if (!cleaned) return null;
    if (byteLength(cleaned) > 512) {
      return t('rcloneWizard.validation.pathMaxBytes', { max: '512' });
    }
    if (CONTROL_CHAR_RE.test(cleaned)) return t('rcloneWizard.validation.pathNoControl');
    if (hasDotDotSegment(cleaned)) return t('rcloneWizard.validation.pathNoDotDot');
    const combined = `${nameForLength.trim()}:${cleaned}`;
    if (byteLength(combined) > 1024) {
      return t('rcloneWizard.validation.pathMaxBytes', { max: '1,024' });
    }
    return null;
  }

  function validateTextOpt(raw: string, required: boolean, maxBytes: number): string | null {
    const v = raw.trim();
    if (!v) return required ? t('rcloneWizard.validation.required') : null;
    if (byteLength(v) > maxBytes) {
      return t('rcloneWizard.validation.maxBytes', { max: maxBytes.toLocaleString('en-US') });
    }
    if (CONTROL_CHAR_RE.test(v)) return t('rcloneWizard.validation.noControlChars');
    return null;
  }

  function validateUrlOpt(raw: string, required: boolean, maxBytes: number): string | null {
    const baseErr = validateTextOpt(raw, required, maxBytes);
    if (baseErr) return baseErr;
    const v = raw.trim();
    if (!v) return null;
    if (v.includes(' ') || v.includes('\t')) {
      return t('rcloneWizard.validation.invalidUrl');
    }
    try {
      const parsed = new URL(v);
      if ((parsed.protocol !== 'http:' && parsed.protocol !== 'https:') || !parsed.host) {
        return t('rcloneWizard.validation.invalidUrl');
      }
    } catch {
      return t('rcloneWizard.validation.invalidUrl');
    }
    return null;
  }

  function validateTokenOpt(raw: string): string | null {
    const v = raw.trim();
    if (!v) return t('rcloneWizard.validation.tokenRequired');
    if (byteLength(v) > 16384) {
      return t('rcloneWizard.validation.maxBytes', { max: '16,384' });
    }
    try {
      const parsed: unknown = JSON.parse(v);
      if (
        !parsed ||
        typeof parsed !== 'object' ||
        Array.isArray(parsed) ||
        Object.keys(parsed as Record<string, unknown>).length === 0
      ) {
        return t('rcloneWizard.validation.tokenInvalidJson');
      }
    } catch {
      return t('rcloneWizard.validation.tokenInvalidJson');
    }
    return null;
  }

  const allStep2Errors = $derived.by<FieldErrorMap>(() => {
    const errs: FieldErrorMap = {};
    if (!providerMeta) return errs;
    const opts = currentOptions;

    if (!providerMeta.needsConfig) {
      const pathErr = validateLocalPath(localPath);
      if (pathErr) errs.path = pathErr;
      return errs;
    }

    const nameErr = validateRemoteName(remoteName);
    if (nameErr) errs.remote_name = nameErr;

    const cfgErr = validateConfigPath(configPath);
    if (cfgErr) errs.config_path = cfgErr;

    const pathErr = validateRemoteDestPath(
      remotePath,
      providerMeta.pathKind === 'bucket',
      remoteName
    );
    if (pathErr) errs.path = pathErr;

    switch (providerMeta.id) {
      case 'gdrive':
      case 'onedrive':
      case 'dropbox': {
        const tokenErr = validateTokenOpt(opts.token);
        if (tokenErr) errs.token = tokenErr;
        const cidErr = validateTextOpt(opts.client_id, false, 256);
        if (cidErr) errs.client_id = cidErr;
        const csErr = validateTextOpt(opts.client_secret, false, 256);
        if (csErr) errs.client_secret = csErr;
        const hasCid = opts.client_id.trim() !== '';
        const hasCs = opts.client_secret.trim() !== '';
        if (hasCid !== hasCs) {
          if (!hasCid && !errs.client_id) errs.client_id = t('rcloneWizard.validation.oauthPairRequired');
          if (!hasCs && !errs.client_secret) {
            errs.client_secret = t('rcloneWizard.validation.oauthPairRequired');
          }
        }
        break;
      }
      case 's3': {
        const keyErr = validateTextOpt(opts.access_key_id, true, 512);
        if (keyErr) errs.access_key_id = keyErr;
        const secErr = validateTextOpt(opts.secret_access_key, true, 512);
        if (secErr) errs.secret_access_key = secErr;
        const regErr = validateTextOpt(opts.region, false, 64);
        if (regErr) errs.region = regErr;
        break;
      }
      case 'r2': {
        const keyErr = validateTextOpt(opts.access_key_id, true, 512);
        if (keyErr) errs.access_key_id = keyErr;
        const secErr = validateTextOpt(opts.secret_access_key, true, 512);
        if (secErr) errs.secret_access_key = secErr;
        const epErr = validateUrlOpt(opts.endpoint, true, 1024);
        if (epErr) errs.endpoint = epErr;
        break;
      }
      case 's3compat': {
        const epErr = validateUrlOpt(opts.endpoint, true, 1024);
        if (epErr) errs.endpoint = epErr;
        const keyErr = validateTextOpt(opts.access_key_id, true, 512);
        if (keyErr) errs.access_key_id = keyErr;
        const secErr = validateTextOpt(opts.secret_access_key, true, 512);
        if (secErr) errs.secret_access_key = secErr;
        const regErr = validateTextOpt(opts.region, false, 64);
        if (regErr) errs.region = regErr;
        break;
      }
      case 'webdav': {
        const urlErr = validateUrlOpt(opts.url, true, 1024);
        if (urlErr) errs.url = urlErr;
        const userErr = validateTextOpt(opts.user, true, 256);
        if (userErr) errs.user = userErr;
        const passErr = validateTextOpt(opts.pass, true, 256);
        if (passErr) errs.pass = passErr;
        break;
      }
    }

    return errs;
  });

  const step2Valid = $derived(Object.keys(allStep2Errors).length === 0);

  function fieldError(field: string): string | undefined {
    const err = allStep2Errors[field];
    if (!err) return undefined;
    if (showAllStep2Errors || touched[field]) return err;
    return undefined;
  }

  function markTouched(field: string) {
    if (!touched[field]) {
      touched = { ...touched, [field]: true };
    }
  }

  function invalidateTest() {
    testResult = null;
    testError = null;
    testedFingerprint = null;
    applyError = null;
  }

  function buildProviderOptions(id: RcloneRemoteProvider): Record<string, string> | undefined {
    const opts = optionsByProvider[id];
    const out: Record<string, string> = {};
    const addIfSet = (key: string, value: string) => {
      const trimmed = value.trim();
      if (trimmed) out[key] = trimmed;
    };

    switch (id) {
      case 'gdrive':
        addIfSet('token', opts.token);
        addIfSet('client_id', opts.client_id);
        addIfSet('client_secret', opts.client_secret);
        return out;
      case 'onedrive':
        addIfSet('token', opts.token);
        addIfSet('client_id', opts.client_id);
        addIfSet('client_secret', opts.client_secret);
        addIfSet('drive_type', opts.drive_type);
        return out;
      case 'dropbox':
        addIfSet('token', opts.token);
        addIfSet('client_id', opts.client_id);
        addIfSet('client_secret', opts.client_secret);
        return out;
      case 's3':
        addIfSet('access_key_id', opts.access_key_id);
        addIfSet('secret_access_key', opts.secret_access_key);
        addIfSet('region', opts.region);
        return out;
      case 'r2':
        addIfSet('access_key_id', opts.access_key_id);
        addIfSet('secret_access_key', opts.secret_access_key);
        addIfSet('endpoint', opts.endpoint);
        return out;
      case 's3compat':
        addIfSet('endpoint', opts.endpoint);
        addIfSet('access_key_id', opts.access_key_id);
        addIfSet('secret_access_key', opts.secret_access_key);
        addIfSet('region', opts.region);
        // Send an explicit boolean: rclone's default for force_path_style is
        // true, so an unchecked box must send "false" rather than omit it.
        out.force_path_style = opts.force_path_style ? 'true' : 'false';
        return out;
      case 'webdav':
        addIfSet('url', opts.url);
        addIfSet('user', opts.user);
        addIfSet('pass', opts.pass);
        addIfSet('vendor', opts.vendor);
        return out;
      case 'local':
        return undefined;
    }
  }

  function buildSpec(includeEnableCloud: boolean): RcloneRemoteSpec {
    if (!providerMeta) {
      throw new Error('Provider not selected');
    }
    if (!providerMeta.needsConfig) {
      const spec: RcloneRemoteSpec = {
        provider: 'local',
        path: localPath.trim()
      };
      if (includeEnableCloud && effectiveEnableCloud) {
        spec.enable_cloud = true;
      }
      return spec;
    }
    const spec: RcloneRemoteSpec = {
      provider: providerMeta.id,
      remote_name: remoteName.trim(),
      path: trimSlashes(remotePath.trim()),
      config_path: configPath.trim(),
      options: buildProviderOptions(providerMeta.id)
    };
    if (includeEnableCloud && effectiveEnableCloud) {
      spec.enable_cloud = true;
    }
    return spec;
  }

  const formFingerprint = $derived.by(() => {
    if (!providerMeta) return '';
    return JSON.stringify(buildSpec(false));
  });

  const activeTestResult = $derived(
    testedFingerprint !== null && testedFingerprint === formFingerprint ? testResult : null
  );
  const activeTestError = $derived(
    testedFingerprint !== null && testedFingerprint === formFingerprint ? testError : null
  );
  const testPassed = $derived(activeTestResult?.ok === true);
  const canApply = $derived(testPassed && !busy);

  const destinationSummary = $derived.by(() => {
    if (!providerMeta) return '';
    if (!providerMeta.needsConfig) return localPath.trim();
    const name = remoteName.trim();
    if (!name) return '';
    const cleaned = trimSlashes(remotePath.trim());
    return cleaned ? `${name}:${cleaned}` : `${name}:`;
  });

  const destinationPreview = $derived.by(() => {
    const fileToken = t('rcloneWizard.destPreviewFilename');
    if (!providerMeta) return t('rcloneWizard.destPreviewEmpty');
    if (!providerMeta.needsConfig) {
      const dir = localPath.trim();
      if (!dir) return t('rcloneWizard.destPreviewEmpty');
      const stripped = dir.length > 1 ? dir.replace(/[/\\]+$/, '') : dir;
      if (stripped === '/' || stripped.endsWith('/')) return `${stripped}${fileToken}`;
      if (stripped.endsWith('\\')) return `${stripped}${fileToken}`;
      return `${stripped}/${fileToken}`;
    }
    const name = remoteName.trim();
    if (!name) return t('rcloneWizard.destPreviewEmpty');
    const cleaned = trimSlashes(remotePath.trim());
    return cleaned ? `${name}:${cleaned}/${fileToken}` : `${name}:${fileToken}`;
  });

  const authorizeCommand = $derived(
    providerMeta?.authorizeType ? `rclone authorize "${providerMeta.authorizeType}"` : ''
  );
  const authorizeCustomCommand = $derived(
    providerMeta?.authorizeType
      ? `rclone authorize "${providerMeta.authorizeType}" "<client_id>" "<client_secret>"`
      : ''
  );

  const driveTypeSummaryLabel = $derived.by(() => {
    switch (currentOptions.drive_type) {
      case 'personal':
        return t('rcloneWizard.field.driveType.personal');
      case 'business':
        return t('rcloneWizard.field.driveType.business');
      default:
        return '';
    }
  });

  const vendorSummaryLabel = $derived.by(() => {
    switch (currentOptions.vendor) {
      case 'nextcloud':
        return t('rcloneWizard.field.vendor.nextcloud');
      case 'owncloud':
        return t('rcloneWizard.field.vendor.owncloud');
      case 'sharepoint':
        return t('rcloneWizard.field.vendor.sharepoint');
      case 'other':
        return t('rcloneWizard.field.vendor.other');
      default:
        return '';
    }
  });

  const stepMeta = $derived([
    { num: 1 as WizardStep, title: t('rcloneWizard.step1Title') },
    { num: 2 as WizardStep, title: t('rcloneWizard.step2Title') },
    { num: 3 as WizardStep, title: t('rcloneWizard.step3Title') }
  ]);

  function resetWizardState(initialSettings: RecordingSettings) {
    sessionSeq += 1;
    step = 1;
    selectedProvider = null;
    remoteName = '';
    remotePath = '';
    localPath = '';
    configPath = initialSettings.rclone_config.trim();
    optionsByProvider = createEmptyOptionsMap();
    revealSecrets = {};
    touched = {};
    showAllStep2Errors = false;
    enableCloud = initialSettings.enabled;
    testing = false;
    applying = false;
    testResult = null;
    testError = null;
    testedFingerprint = null;
    applyError = null;
  }

  function clearSecretsAndTransient() {
    sessionSeq += 1;
    optionsByProvider = createEmptyOptionsMap();
    revealSecrets = {};
    touched = {};
    showAllStep2Errors = false;
    testing = false;
    applying = false;
    testResult = null;
    testError = null;
    testedFingerprint = null;
    applyError = null;
  }

  $effect(() => {
    const isOpen = open;
    if (isOpen && !wasOpen) {
      wasOpen = true;
      const currentSettings = untrack(() => settings);
      untrack(() => resetWizardState(currentSettings));
    } else if (!isOpen && wasOpen) {
      wasOpen = false;
      untrack(() => clearSecretsAndTransient());
    }
  });

  function selectProvider(meta: ProviderMeta) {
    if (busy) return;
    const prev = selectedProvider;
    selectedProvider = meta.id;
    if (meta.needsConfig) {
      const trimmed = remoteName.trim();
      if (!trimmed || DEFAULT_REMOTE_NAMES.has(trimmed)) {
        remoteName = meta.defaultRemoteName;
      }
    }
    if (prev !== meta.id) {
      showAllStep2Errors = false;
      touched = {};
      invalidateTest();
    }
  }

  function updateOption<K extends keyof ProviderFormOptions>(
    key: K,
    value: ProviderFormOptions[K]
  ) {
    if (!selectedProvider) return;
    optionsByProvider = {
      ...optionsByProvider,
      [selectedProvider]: {
        ...optionsByProvider[selectedProvider],
        [key]: value
      }
    };
    invalidateTest();
  }

  function toggleReveal(key: string) {
    revealSecrets = { ...revealSecrets, [key]: !revealSecrets[key] };
  }

  async function focusSelector(selector: string) {
    await tick();
    document.querySelector<HTMLElement>(selector)?.focus();
  }

  function goToStep(target: WizardStep) {
    if (busy) return;
    step = target;
    void focusSelector('[data-rclone-wizard-content]');
  }

  async function advanceFromStep2() {
    if (busy || !providerMeta) return;
    if (!step2Valid) {
      showAllStep2Errors = true;
      await tick();
      const firstInvalid = document.querySelector<HTMLElement>(
        '[data-rclone-wizard-content] [aria-invalid="true"]'
      );
      firstInvalid?.focus();
      return;
    }
    goToStep(3);
  }

  async function handleTestConnection() {
    if (busy || !providerMeta || !step2Valid) return;
    const seq = ++sessionSeq;
    const spec = buildSpec(false);
    const fp = JSON.stringify(spec);
    testing = true;
    testResult = null;
    testError = null;
    testedFingerprint = null;
    applyError = null;
    try {
      const res = await api.testRcloneRemote(spec);
      if (seq !== sessionSeq) return;
      testResult = res;
      testedFingerprint = fp;
      if (!res.ok) {
        toast.error(res.error || t('rcloneWizard.testFailedGeneric'));
      }
    } catch (err) {
      if (seq !== sessionSeq) return;
      if (err instanceof ApiError && err.status === 401) return;
      const msg =
        err instanceof Error && err.message ? err.message : t('rcloneWizard.testFailedGeneric');
      testError = msg;
      testedFingerprint = fp;
      toast.error(msg);
    } finally {
      if (seq === sessionSeq) {
        testing = false;
      }
    }
  }

  async function handleApply() {
    if (!canApply || !providerMeta) return;
    const seq = ++sessionSeq;
    const spec = buildSpec(true);
    applying = true;
    applyError = null;
    try {
      const view = await api.configureRcloneRemote(spec);
      if (seq !== sessionSeq) return;
      toast.success(t('rcloneWizard.toastSuccess'));
      onconfigured(view);
      onclose();
    } catch (err) {
      if (seq !== sessionSeq) return;
      if (err instanceof ApiError && err.status === 401) return;
      const msg = err instanceof Error && err.message ? err.message : t('rcloneWizard.applyFailed');
      applyError = msg;
      toast.error(msg);
      void focusSelector('[data-rclone-wizard-apply-error]');
    } finally {
      if (seq === sessionSeq) {
        applying = false;
      }
    }
  }

  function handleClose() {
    if (busy) return;
    onclose();
  }

  function describedBy(id: string, hasError: boolean, hasHelp = true): string | undefined {
    const ids: string[] = [];
    if (hasError) ids.push(`${id}-error`);
    if (hasHelp) ids.push(`${id}-help`);
    return ids.length > 0 ? ids.join(' ') : undefined;
  }

  function inputClass(hasError: boolean, mono = false): string {
    return `block min-h-[42px] w-full rounded-xl border bg-zinc-900/80 px-3.5 text-sm text-zinc-100 placeholder:text-zinc-500 focus:outline-none focus:ring-2 disabled:cursor-not-allowed disabled:opacity-55 ${
      mono ? 'font-mono text-xs sm:text-sm placeholder:font-sans' : ''
    } ${
      hasError
        ? 'border-rose-500/60 focus:border-rose-400 focus:ring-rose-400/25'
        : 'border-white/12 focus:border-emerald-400/60 focus:ring-emerald-400/25'
    }`;
  }
</script>

{#snippet secretField(
  id: string,
  fieldKey: 'client_secret' | 'secret_access_key' | 'pass',
  label: string,
  placeholder: string,
  required: boolean,
  helpText?: string
)}
  {const err = $derived(fieldError(fieldKey))}
  {const revealed = $derived(Boolean(revealSecrets[fieldKey]))}
  <div class="space-y-1.5">
    <label for={id} class="block text-sm font-medium text-zinc-200">
      {label}{#if required}<span class="ml-1 text-rose-400" aria-hidden="true">*</span>{/if}
    </label>
    <div class="relative">
      <input
        {id}
        type={revealed ? 'text' : 'password'}
        autocomplete="off"
        autocapitalize="none"
        spellcheck="false"
        disabled={busy}
        value={currentOptions[fieldKey]}
        oninput={(e) => updateOption(fieldKey, e.currentTarget.value)}
        onblur={() => markTouched(fieldKey)}
        {placeholder}
        aria-required={required ? 'true' : undefined}
        aria-invalid={err ? 'true' : undefined}
        aria-describedby={describedBy(id, Boolean(err), Boolean(helpText))}
        class={`${inputClass(Boolean(err), true)} pr-11`}
      />
      <button
        type="button"
        disabled={busy}
        onclick={() => toggleReveal(fieldKey)}
        aria-label={revealed ? t('rcloneWizard.field.hideSecretAria') : t('rcloneWizard.field.showSecretAria')}
        class="absolute top-1/2 right-1.5 inline-flex h-8 w-8 -translate-y-1/2 cursor-pointer items-center justify-center rounded-lg text-zinc-400 transition-colors hover:bg-white/6 hover:text-zinc-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-50"
      >
        <Icon name={revealed ? 'eye-off' : 'eye'} size={15} />
      </button>
    </div>
    {#if err}
      <p id={`${id}-error`} role="alert" class="text-xs text-rose-300">{err}</p>
    {/if}
    {#if helpText}
      <p id={`${id}-help`} class="text-xs leading-relaxed text-zinc-400">{helpText}</p>
    {/if}
  </div>
{/snippet}

<Modal
  {open}
  title={t('rcloneWizard.title')}
  description={t('rcloneWizard.desc')}
  size="xl"
  dismissible={!busy}
  onclose={handleClose}
>
  <div
    class="min-w-0 space-y-5 focus:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-emerald-400/60"
    tabindex="-1"
    data-rclone-wizard-content
  >
    <!-- Stepper -->
    <nav aria-label={t('rcloneWizard.stepsAria')} class="space-y-2">
      <div class="flex items-center justify-between text-[11px] font-medium text-zinc-400 sm:hidden">
        <span>{t('rcloneWizard.stepProgress', { current: step, total: 3 })}</span>
        <span class="text-zinc-200">{stepMeta[step - 1].title}</span>
      </div>

      <ol class="grid grid-cols-3 gap-2">
        {#each stepMeta as item (item.num)}
          {const active = $derived(step === item.num)}
          {const completed = $derived(step > item.num)}
          <li aria-current={active ? 'step' : undefined} class="min-w-0">
            <button
              type="button"
              disabled={!completed || busy}
              onclick={() => {
                if (completed) goToStep(item.num);
              }}
              class={`flex w-full items-center justify-center gap-2 rounded-xl border px-2 py-2 text-left transition-colors sm:justify-start sm:px-3 ${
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
              <span class="hidden min-w-0 truncate text-xs font-medium sm:inline">
                {item.title}
              </span>
            </button>
          </li>
        {/each}
      </ol>
    </nav>

    <!-- STEP 1: Provider picker -->
    {#if step === 1}
      <div class="space-y-3">
        <p class="text-sm font-medium text-zinc-200">{t('rcloneWizard.step1Hint')}</p>

        <div
          role="radiogroup"
          aria-label={t('rcloneWizard.providerGroupAria')}
          class="grid grid-cols-1 gap-2.5 sm:grid-cols-2"
        >
          {#each PROVIDERS as item (item.id)}
            {const selected = $derived(selectedProvider === item.id)}
            {const badge = $derived(AUTH_BADGE_META[item.auth])}
            <button
              type="button"
              role="radio"
              aria-checked={selected}
              onclick={() => selectProvider(item)}
              class={`flex min-w-0 cursor-pointer flex-col gap-2 rounded-xl border p-3.5 text-left transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 ${
                selected
                  ? 'border-emerald-400/60 bg-emerald-500/12 text-zinc-50 ring-1 ring-emerald-400/30'
                  : 'border-white/10 bg-zinc-900/70 text-zinc-200 hover:border-white/20 hover:bg-zinc-800/75'
              }`}
            >
              <div class="flex min-w-0 items-center justify-between gap-2">
                <div class="flex min-w-0 items-center gap-2">
                  <span
                    class={`flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border ${
                      selected
                        ? 'border-emerald-400/40 bg-emerald-500/20 text-emerald-300'
                        : 'border-white/10 bg-zinc-950/70 text-zinc-300'
                    }`}
                  >
                    <Icon name={item.icon} size={15} />
                  </span>
                  <span class="truncate text-sm font-semibold text-zinc-100">
                    {t(item.titleKey)}
                  </span>
                </div>
                <span
                  class={`inline-flex shrink-0 items-center rounded-full border px-2 py-0.5 text-[10px] font-medium whitespace-nowrap ${badge.cls}`}
                >
                  {t(badge.labelKey)}
                </span>
              </div>
              <p class="text-xs leading-relaxed text-zinc-400">{t(item.subtitleKey)}</p>
            </button>
          {/each}
        </div>
      </div>

    <!-- STEP 2: Connection form -->
    {:else if step === 2 && providerMeta}
      <div class="min-w-0 space-y-5">
        <!-- Selected provider header strip -->
        <div class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-white/10 bg-zinc-900/70 px-3.5 py-2.5">
          <div class="flex min-w-0 items-center gap-2">
            <Icon name={providerMeta.icon} size={15} class="text-emerald-400" />
            <span class="truncate text-sm font-semibold text-zinc-100">
              {t(providerMeta.titleKey)}
            </span>
          </div>
          <span
            class={`inline-flex shrink-0 items-center rounded-full border px-2 py-0.5 text-[10px] font-medium whitespace-nowrap ${AUTH_BADGE_META[providerMeta.auth].cls}`}
          >
            {t(AUTH_BADGE_META[providerMeta.auth].labelKey)}
          </span>
        </div>

        {#if !providerMeta.needsConfig}
          <!-- Local directory -->
          <div class="flex items-start gap-2.5 rounded-xl border border-sky-500/25 bg-sky-500/8 px-3.5 py-2.5 text-xs leading-relaxed text-sky-100/95">
            <Icon name="info" size={15} class="mt-0.5 shrink-0 text-sky-400" />
            <p class="min-w-0">{t('rcloneWizard.localNote')}</p>
          </div>

          <div class="space-y-1.5">
            <label for="rw-local-path" class="block text-sm font-medium text-zinc-200">
              {t('rcloneWizard.field.pathLocal.label')}<span class="ml-1 text-rose-400" aria-hidden="true">*</span>
            </label>
            <input
              id="rw-local-path"
              type="text"
              autocomplete="off"
              autocapitalize="none"
              spellcheck="false"
              disabled={busy}
              value={localPath}
              oninput={(e) => {
                localPath = e.currentTarget.value;
                invalidateTest();
              }}
              onblur={() => markTouched('path')}
              placeholder={t('rcloneWizard.field.pathLocal.placeholder')}
              aria-required="true"
              aria-invalid={fieldError('path') ? 'true' : undefined}
              aria-describedby={describedBy('rw-local-path', Boolean(fieldError('path')))}
              class={inputClass(Boolean(fieldError('path')), true)}
            />
            {#if fieldError('path')}
              <p id="rw-local-path-error" role="alert" class="text-xs text-rose-300">
                {fieldError('path')}
              </p>
            {/if}
            <p id="rw-local-path-help" class="text-xs leading-relaxed text-zinc-400">
              {t('rcloneWizard.field.pathLocal.help')}
            </p>
          </div>
        {:else}
          <!-- Common fields for config-based providers -->
          <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <!-- Remote name -->
            <div class="space-y-1.5">
              <label for="rw-remote-name" class="block text-sm font-medium text-zinc-200">
                {t('rcloneWizard.field.remoteName.label')}<span class="ml-1 text-rose-400" aria-hidden="true">*</span>
              </label>
              <input
                id="rw-remote-name"
                type="text"
                autocomplete="off"
                autocapitalize="none"
                spellcheck="false"
                disabled={busy}
                value={remoteName}
                oninput={(e) => {
                  remoteName = e.currentTarget.value;
                  invalidateTest();
                }}
                onblur={() => markTouched('remote_name')}
                placeholder={providerMeta.defaultRemoteName}
                aria-required="true"
                aria-invalid={fieldError('remote_name') ? 'true' : undefined}
                aria-describedby={describedBy('rw-remote-name', Boolean(fieldError('remote_name')))}
                class={inputClass(Boolean(fieldError('remote_name')), true)}
              />
              {#if fieldError('remote_name')}
                <p id="rw-remote-name-error" role="alert" class="text-xs text-rose-300">
                  {fieldError('remote_name')}
                </p>
              {/if}
              <p id="rw-remote-name-help" class="text-xs leading-relaxed text-zinc-400">
                {t('rcloneWizard.field.remoteName.help')}
              </p>
            </div>

            <!-- Destination path -->
            <div class="space-y-1.5">
              {const isBucket = $derived(providerMeta.pathKind === 'bucket')}
              <label for="rw-dest-path" class="block text-sm font-medium text-zinc-200">
                {isBucket ? t('rcloneWizard.field.pathBucket.label') : t('rcloneWizard.field.pathFolder.label')}{#if isBucket}<span class="ml-1 text-rose-400" aria-hidden="true">*</span>{/if}
              </label>
              <input
                id="rw-dest-path"
                type="text"
                autocomplete="off"
                autocapitalize="none"
                spellcheck="false"
                disabled={busy}
                value={remotePath}
                oninput={(e) => {
                  remotePath = e.currentTarget.value;
                  invalidateTest();
                }}
                onblur={() => markTouched('path')}
                placeholder={isBucket
                  ? t('rcloneWizard.field.pathBucket.placeholder')
                  : t('rcloneWizard.field.pathFolder.placeholder')}
                aria-required={isBucket ? 'true' : undefined}
                aria-invalid={fieldError('path') ? 'true' : undefined}
                aria-describedby={describedBy('rw-dest-path', Boolean(fieldError('path')))}
                class={inputClass(Boolean(fieldError('path')), true)}
              />
              {#if fieldError('path')}
                <p id="rw-dest-path-error" role="alert" class="text-xs text-rose-300">
                  {fieldError('path')}
                </p>
              {/if}
              <p id="rw-dest-path-help" class="text-xs leading-relaxed text-zinc-400">
                {isBucket
                  ? t('rcloneWizard.field.pathBucket.help')
                  : t('rcloneWizard.field.pathFolder.help')}
              </p>
            </div>

            <!-- rclone config path -->
            <div class="space-y-1.5 sm:col-span-2">
              <label for="rw-config-path" class="block text-sm font-medium text-zinc-200">
                {t('rcloneWizard.field.configPath.label')}<span class="ml-1 text-rose-400" aria-hidden="true">*</span>
              </label>
              <input
                id="rw-config-path"
                type="text"
                autocomplete="off"
                autocapitalize="none"
                spellcheck="false"
                disabled={busy}
                value={configPath}
                oninput={(e) => {
                  configPath = e.currentTarget.value;
                  invalidateTest();
                }}
                onblur={() => markTouched('config_path')}
                placeholder={t('rcloneWizard.field.configPath.placeholder')}
                aria-required="true"
                aria-invalid={fieldError('config_path') ? 'true' : undefined}
                aria-describedby={describedBy('rw-config-path', Boolean(fieldError('config_path')))}
                class={inputClass(Boolean(fieldError('config_path')), true)}
              />
              {#if fieldError('config_path')}
                <p id="rw-config-path-error" role="alert" class="text-xs text-rose-300">
                  {fieldError('config_path')}
                </p>
              {/if}
              <p id="rw-config-path-help" class="text-xs leading-relaxed text-zinc-400">
                {t('rcloneWizard.field.configPath.help')}
              </p>
            </div>
          </div>
        {/if}

        <!-- Live destination preview -->
        <div class="rounded-xl border border-emerald-500/25 bg-emerald-500/8 px-3.5 py-2.5 text-xs">
          <div class="flex flex-wrap items-baseline gap-x-1.5 gap-y-0.5">
            <span class="shrink-0 font-medium text-emerald-300">
              {t('rcloneWizard.destPreviewLabel')}
            </span>
            <code class="font-mono break-all text-emerald-100">{destinationPreview}</code>
          </div>
        </div>

        <!-- Provider-specific fields -->
        {#if providerMeta.id === 'gdrive' || providerMeta.id === 'onedrive' || providerMeta.id === 'dropbox'}
          <!-- OAuth guidance box -->
          <div class="space-y-2.5 rounded-xl border border-sky-500/25 bg-sky-500/8 p-3.5 text-xs text-sky-100">
            <div class="flex items-center gap-2 font-semibold text-sky-200">
              <Icon name="key" size={14} class="text-sky-400" />
              <span>{t('rcloneWizard.oauth.title')}</span>
            </div>
            <ol class="list-decimal space-y-1.5 pl-4 leading-relaxed text-sky-100/95">
              <li>
                <span>{t('rcloneWizard.oauth.step1')}</span>
                <div class="mt-1.5 flex items-center gap-2 rounded-lg border border-sky-400/25 bg-zinc-950/80 px-3 py-2">
                  <code class="min-w-0 flex-1 overflow-x-auto font-mono text-[11px] whitespace-nowrap text-emerald-300 sm:text-xs">
                    {authorizeCommand}
                  </code>
                  <CopyButton
                    value={authorizeCommand}
                    label={t('rcloneWizard.oauth.copyCommandAria')}
                    compact
                    variant="subtle"
                  />
                </div>
                <p class="mt-1 text-[11px] leading-relaxed break-all text-sky-200/80">
                  {t('rcloneWizard.oauth.customClientHint', { cmd: authorizeCustomCommand })}
                </p>
              </li>
              <li>{t('rcloneWizard.oauth.step2')}</li>
              <li>{t('rcloneWizard.oauth.step3')}</li>
            </ol>
            <p class="border-t border-sky-400/20 pt-2 text-[11px] leading-relaxed text-sky-200/85">
              {t('rcloneWizard.oauth.storageNote')}
            </p>
          </div>

          <!-- Token textarea -->
          <div class="space-y-1.5">
            <label for="rw-token" class="block text-sm font-medium text-zinc-200">
              {t('rcloneWizard.field.token.label')}<span class="ml-1 text-rose-400" aria-hidden="true">*</span>
            </label>
            <textarea
              id="rw-token"
              rows="5"
              autocomplete="off"
              autocapitalize="none"
              spellcheck="false"
              disabled={busy}
              value={currentOptions.token}
              oninput={(e) => updateOption('token', e.currentTarget.value)}
              onblur={() => markTouched('token')}
              placeholder={t('rcloneWizard.field.token.placeholder')}
              aria-required="true"
              aria-invalid={fieldError('token') ? 'true' : undefined}
              aria-describedby={describedBy('rw-token', Boolean(fieldError('token')))}
              class={`block min-h-[120px] w-full resize-y rounded-xl border bg-zinc-950/85 px-3.5 py-2.5 font-mono text-xs leading-relaxed text-zinc-100 placeholder:text-zinc-500 focus:outline-none focus:ring-2 disabled:cursor-not-allowed disabled:opacity-55 ${
                fieldError('token')
                  ? 'border-rose-500/60 focus:border-rose-400 focus:ring-rose-400/25'
                  : 'border-white/12 focus:border-emerald-400/60 focus:ring-emerald-400/25'
              }`}
            ></textarea>
            {#if fieldError('token')}
              <p id="rw-token-error" role="alert" class="text-xs text-rose-300">
                {fieldError('token')}
              </p>
            {/if}
            <p id="rw-token-help" class="text-xs leading-relaxed text-zinc-400">
              {t('rcloneWizard.field.token.help')}
            </p>
          </div>

          {#if providerMeta.id === 'onedrive'}
            <div class="space-y-1.5">
              <label for="rw-drive-type" class="block text-sm font-medium text-zinc-200">
                {t('rcloneWizard.field.driveType.label')}
              </label>
              <select
                id="rw-drive-type"
                disabled={busy}
                value={currentOptions.drive_type}
                onchange={(e) => updateOption('drive_type', e.currentTarget.value as DriveTypeValue)}
                class={inputClass(false)}
              >
                <option value="">{t('rcloneWizard.field.driveType.default')}</option>
                <option value="personal">{t('rcloneWizard.field.driveType.personal')}</option>
                <option value="business">{t('rcloneWizard.field.driveType.business')}</option>
              </select>
            </div>
          {/if}

          <!-- Optional client_id + client_secret pair -->
          <div class="space-y-3 rounded-xl border border-white/8 bg-zinc-950/55 p-3.5">
            <div class="space-y-0.5">
              <h4 class="text-xs font-semibold text-zinc-200">
                {t('rcloneWizard.field.oauthPairGroupTitle')}
              </h4>
              <p class="text-[11px] leading-relaxed text-zinc-400">
                {t('rcloneWizard.field.oauthPairGroupDesc')}
              </p>
            </div>
            <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
              <div class="space-y-1.5">
                <label for="rw-client-id" class="block text-sm font-medium text-zinc-200">
                  {t('rcloneWizard.field.clientId.label')}
                </label>
                <input
                  id="rw-client-id"
                  type="text"
                  autocomplete="off"
                  autocapitalize="none"
                  spellcheck="false"
                  disabled={busy}
                  value={currentOptions.client_id}
                  oninput={(e) => updateOption('client_id', e.currentTarget.value)}
                  onblur={() => markTouched('client_id')}
                  placeholder={t('rcloneWizard.field.clientId.placeholder')}
                  aria-invalid={fieldError('client_id') ? 'true' : undefined}
                  aria-describedby={describedBy('rw-client-id', Boolean(fieldError('client_id')))}
                  class={inputClass(Boolean(fieldError('client_id')), true)}
                />
                {#if fieldError('client_id')}
                  <p id="rw-client-id-error" role="alert" class="text-xs text-rose-300">
                    {fieldError('client_id')}
                  </p>
                {/if}
                <p id="rw-client-id-help" class="text-xs leading-relaxed text-zinc-400">
                  {t('rcloneWizard.field.clientId.help')}
                </p>
              </div>

              {@render secretField(
                'rw-client-secret',
                'client_secret',
                t('rcloneWizard.field.clientSecret.label'),
                t('rcloneWizard.field.clientSecret.placeholder'),
                false,
                t('rcloneWizard.field.clientSecret.help')
              )}
            </div>
          </div>

        {:else if providerMeta.id === 's3'}
          <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <div class="space-y-1.5">
              <label for="rw-s3-access-key" class="block text-sm font-medium text-zinc-200">
                {t('rcloneWizard.field.accessKeyId.label')}<span class="ml-1 text-rose-400" aria-hidden="true">*</span>
              </label>
              <input
                id="rw-s3-access-key"
                type="text"
                autocomplete="off"
                autocapitalize="none"
                spellcheck="false"
                disabled={busy}
                value={currentOptions.access_key_id}
                oninput={(e) => updateOption('access_key_id', e.currentTarget.value)}
                onblur={() => markTouched('access_key_id')}
                placeholder={t('rcloneWizard.field.accessKeyId.placeholder')}
                aria-required="true"
                aria-invalid={fieldError('access_key_id') ? 'true' : undefined}
                aria-describedby={describedBy('rw-s3-access-key', Boolean(fieldError('access_key_id')), false)}
                class={inputClass(Boolean(fieldError('access_key_id')), true)}
              />
              {#if fieldError('access_key_id')}
                <p id="rw-s3-access-key-error" role="alert" class="text-xs text-rose-300">
                  {fieldError('access_key_id')}
                </p>
              {/if}
            </div>

            {@render secretField(
              'rw-s3-secret-key',
              'secret_access_key',
              t('rcloneWizard.field.secretAccessKey.label'),
              t('rcloneWizard.field.secretAccessKey.placeholder'),
              true
            )}

            <div class="space-y-1.5 sm:col-span-2">
              <label for="rw-s3-region" class="block text-sm font-medium text-zinc-200">
                {t('rcloneWizard.field.region.label')}
              </label>
              <input
                id="rw-s3-region"
                type="text"
                autocomplete="off"
                autocapitalize="none"
                spellcheck="false"
                disabled={busy}
                value={currentOptions.region}
                oninput={(e) => updateOption('region', e.currentTarget.value)}
                onblur={() => markTouched('region')}
                placeholder={t('rcloneWizard.field.region.placeholder')}
                aria-invalid={fieldError('region') ? 'true' : undefined}
                aria-describedby={describedBy('rw-s3-region', Boolean(fieldError('region')))}
                class={inputClass(Boolean(fieldError('region')), true)}
              />
              {#if fieldError('region')}
                <p id="rw-s3-region-error" role="alert" class="text-xs text-rose-300">
                  {fieldError('region')}
                </p>
              {/if}
              <p id="rw-s3-region-help" class="text-xs leading-relaxed text-zinc-400">
                {t('rcloneWizard.field.region.help')}
              </p>
            </div>
          </div>

        {:else if providerMeta.id === 'r2'}
          <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <div class="space-y-1.5 sm:col-span-2">
              <label for="rw-r2-endpoint" class="block text-sm font-medium text-zinc-200">
                {t('rcloneWizard.field.endpoint.label')}<span class="ml-1 text-rose-400" aria-hidden="true">*</span>
              </label>
              <input
                id="rw-r2-endpoint"
                type="url"
                autocomplete="off"
                autocapitalize="none"
                spellcheck="false"
                disabled={busy}
                value={currentOptions.endpoint}
                oninput={(e) => updateOption('endpoint', e.currentTarget.value)}
                onblur={() => markTouched('endpoint')}
                placeholder={t('rcloneWizard.field.endpoint.r2Placeholder')}
                aria-required="true"
                aria-invalid={fieldError('endpoint') ? 'true' : undefined}
                aria-describedby={describedBy('rw-r2-endpoint', Boolean(fieldError('endpoint')))}
                class={inputClass(Boolean(fieldError('endpoint')), true)}
              />
              {#if fieldError('endpoint')}
                <p id="rw-r2-endpoint-error" role="alert" class="text-xs text-rose-300">
                  {fieldError('endpoint')}
                </p>
              {/if}
              <p id="rw-r2-endpoint-help" class="text-xs leading-relaxed text-zinc-400">
                {t('rcloneWizard.field.endpoint.help')}
              </p>
            </div>

            <div class="space-y-1.5">
              <label for="rw-r2-access-key" class="block text-sm font-medium text-zinc-200">
                {t('rcloneWizard.field.accessKeyId.label')}<span class="ml-1 text-rose-400" aria-hidden="true">*</span>
              </label>
              <input
                id="rw-r2-access-key"
                type="text"
                autocomplete="off"
                autocapitalize="none"
                spellcheck="false"
                disabled={busy}
                value={currentOptions.access_key_id}
                oninput={(e) => updateOption('access_key_id', e.currentTarget.value)}
                onblur={() => markTouched('access_key_id')}
                placeholder={t('rcloneWizard.field.accessKeyId.placeholder')}
                aria-required="true"
                aria-invalid={fieldError('access_key_id') ? 'true' : undefined}
                aria-describedby={describedBy('rw-r2-access-key', Boolean(fieldError('access_key_id')), false)}
                class={inputClass(Boolean(fieldError('access_key_id')), true)}
              />
              {#if fieldError('access_key_id')}
                <p id="rw-r2-access-key-error" role="alert" class="text-xs text-rose-300">
                  {fieldError('access_key_id')}
                </p>
              {/if}
            </div>

            {@render secretField(
              'rw-r2-secret-key',
              'secret_access_key',
              t('rcloneWizard.field.secretAccessKey.label'),
              t('rcloneWizard.field.secretAccessKey.placeholder'),
              true
            )}
          </div>

        {:else if providerMeta.id === 's3compat'}
          <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <div class="space-y-1.5 sm:col-span-2">
              <label for="rw-s3c-endpoint" class="block text-sm font-medium text-zinc-200">
                {t('rcloneWizard.field.endpoint.label')}<span class="ml-1 text-rose-400" aria-hidden="true">*</span>
              </label>
              <input
                id="rw-s3c-endpoint"
                type="url"
                autocomplete="off"
                autocapitalize="none"
                spellcheck="false"
                disabled={busy}
                value={currentOptions.endpoint}
                oninput={(e) => updateOption('endpoint', e.currentTarget.value)}
                onblur={() => markTouched('endpoint')}
                placeholder={t('rcloneWizard.field.endpoint.compatPlaceholder')}
                aria-required="true"
                aria-invalid={fieldError('endpoint') ? 'true' : undefined}
                aria-describedby={describedBy('rw-s3c-endpoint', Boolean(fieldError('endpoint')))}
                class={inputClass(Boolean(fieldError('endpoint')), true)}
              />
              {#if fieldError('endpoint')}
                <p id="rw-s3c-endpoint-error" role="alert" class="text-xs text-rose-300">
                  {fieldError('endpoint')}
                </p>
              {/if}
              <p id="rw-s3c-endpoint-help" class="text-xs leading-relaxed text-zinc-400">
                {t('rcloneWizard.field.endpoint.help')}
              </p>
            </div>

            <div class="space-y-1.5">
              <label for="rw-s3c-access-key" class="block text-sm font-medium text-zinc-200">
                {t('rcloneWizard.field.accessKeyId.label')}<span class="ml-1 text-rose-400" aria-hidden="true">*</span>
              </label>
              <input
                id="rw-s3c-access-key"
                type="text"
                autocomplete="off"
                autocapitalize="none"
                spellcheck="false"
                disabled={busy}
                value={currentOptions.access_key_id}
                oninput={(e) => updateOption('access_key_id', e.currentTarget.value)}
                onblur={() => markTouched('access_key_id')}
                placeholder={t('rcloneWizard.field.accessKeyId.placeholder')}
                aria-required="true"
                aria-invalid={fieldError('access_key_id') ? 'true' : undefined}
                aria-describedby={describedBy('rw-s3c-access-key', Boolean(fieldError('access_key_id')), false)}
                class={inputClass(Boolean(fieldError('access_key_id')), true)}
              />
              {#if fieldError('access_key_id')}
                <p id="rw-s3c-access-key-error" role="alert" class="text-xs text-rose-300">
                  {fieldError('access_key_id')}
                </p>
              {/if}
            </div>

            {@render secretField(
              'rw-s3c-secret-key',
              'secret_access_key',
              t('rcloneWizard.field.secretAccessKey.label'),
              t('rcloneWizard.field.secretAccessKey.placeholder'),
              true
            )}

            <div class="space-y-1.5">
              <label for="rw-s3c-region" class="block text-sm font-medium text-zinc-200">
                {t('rcloneWizard.field.region.label')}
              </label>
              <input
                id="rw-s3c-region"
                type="text"
                autocomplete="off"
                autocapitalize="none"
                spellcheck="false"
                disabled={busy}
                value={currentOptions.region}
                oninput={(e) => updateOption('region', e.currentTarget.value)}
                onblur={() => markTouched('region')}
                placeholder={t('rcloneWizard.field.region.placeholder')}
                aria-invalid={fieldError('region') ? 'true' : undefined}
                aria-describedby={describedBy('rw-s3c-region', Boolean(fieldError('region')))}
                class={inputClass(Boolean(fieldError('region')), true)}
              />
              {#if fieldError('region')}
                <p id="rw-s3c-region-error" role="alert" class="text-xs text-rose-300">
                  {fieldError('region')}
                </p>
              {/if}
              <p id="rw-s3c-region-help" class="text-xs leading-relaxed text-zinc-400">
                {t('rcloneWizard.field.region.help')}
              </p>
            </div>

            <div class="flex items-start gap-2.5 rounded-xl border border-white/8 bg-zinc-950/55 p-3 sm:self-end">
              <input
                id="rw-s3c-path-style"
                type="checkbox"
                disabled={busy}
                checked={currentOptions.force_path_style}
                onchange={(e) => updateOption('force_path_style', e.currentTarget.checked)}
                aria-describedby="rw-s3c-path-style-help"
                class="mt-0.5 h-4 w-4 shrink-0 cursor-pointer rounded border-white/20 bg-zinc-900 accent-emerald-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed"
              />
              <div class="min-w-0 space-y-0.5">
                <label
                  for="rw-s3c-path-style"
                  class="block cursor-pointer text-xs font-medium text-zinc-200"
                >
                  {t('rcloneWizard.field.forcePathStyle.label')}
                </label>
                <p id="rw-s3c-path-style-help" class="text-[11px] leading-relaxed text-zinc-400">
                  {t('rcloneWizard.field.forcePathStyle.help')}
                </p>
              </div>
            </div>
          </div>

        {:else if providerMeta.id === 'webdav'}
          <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <div class="space-y-1.5 sm:col-span-2">
              <label for="rw-dav-url" class="block text-sm font-medium text-zinc-200">
                {t('rcloneWizard.field.webdavUrl.label')}<span class="ml-1 text-rose-400" aria-hidden="true">*</span>
              </label>
              <input
                id="rw-dav-url"
                type="url"
                autocomplete="off"
                autocapitalize="none"
                spellcheck="false"
                disabled={busy}
                value={currentOptions.url}
                oninput={(e) => updateOption('url', e.currentTarget.value)}
                onblur={() => markTouched('url')}
                placeholder={t('rcloneWizard.field.webdavUrl.placeholder')}
                aria-required="true"
                aria-invalid={fieldError('url') ? 'true' : undefined}
                aria-describedby={describedBy('rw-dav-url', Boolean(fieldError('url')))}
                class={inputClass(Boolean(fieldError('url')), true)}
              />
              {#if fieldError('url')}
                <p id="rw-dav-url-error" role="alert" class="text-xs text-rose-300">
                  {fieldError('url')}
                </p>
              {/if}
              <p id="rw-dav-url-help" class="text-xs leading-relaxed text-zinc-400">
                {t('rcloneWizard.field.webdavUrl.help')}
              </p>
            </div>

            <div class="space-y-1.5">
              <label for="rw-dav-user" class="block text-sm font-medium text-zinc-200">
                {t('rcloneWizard.field.webdavUser.label')}<span class="ml-1 text-rose-400" aria-hidden="true">*</span>
              </label>
              <input
                id="rw-dav-user"
                type="text"
                autocomplete="off"
                autocapitalize="none"
                spellcheck="false"
                disabled={busy}
                value={currentOptions.user}
                oninput={(e) => updateOption('user', e.currentTarget.value)}
                onblur={() => markTouched('user')}
                placeholder={t('rcloneWizard.field.webdavUser.placeholder')}
                aria-required="true"
                aria-invalid={fieldError('user') ? 'true' : undefined}
                aria-describedby={describedBy('rw-dav-user', Boolean(fieldError('user')), false)}
                class={inputClass(Boolean(fieldError('user')))}
              />
              {#if fieldError('user')}
                <p id="rw-dav-user-error" role="alert" class="text-xs text-rose-300">
                  {fieldError('user')}
                </p>
              {/if}
            </div>

            {@render secretField(
              'rw-dav-pass',
              'pass',
              t('rcloneWizard.field.webdavPass.label'),
              t('rcloneWizard.field.webdavPass.placeholder'),
              true,
              t('rcloneWizard.field.webdavPass.help')
            )}

            <div class="space-y-1.5 sm:col-span-2">
              <label for="rw-dav-vendor" class="block text-sm font-medium text-zinc-200">
                {t('rcloneWizard.field.vendor.label')}
              </label>
              <select
                id="rw-dav-vendor"
                disabled={busy}
                value={currentOptions.vendor}
                onchange={(e) => updateOption('vendor', e.currentTarget.value as VendorValue)}
                class={inputClass(false)}
              >
                <option value="">{t('rcloneWizard.field.vendor.other')}</option>
                <option value="nextcloud">{t('rcloneWizard.field.vendor.nextcloud')}</option>
                <option value="owncloud">{t('rcloneWizard.field.vendor.owncloud')}</option>
                <option value="sharepoint">{t('rcloneWizard.field.vendor.sharepoint')}</option>
                <option value="other">{t('rcloneWizard.field.vendor.other')}</option>
              </select>
            </div>
          </div>
        {/if}
      </div>

    <!-- STEP 3: Test & Apply -->
    {:else if step === 3 && providerMeta}
      <div class="min-w-0 space-y-4">
        <p class="text-sm text-zinc-300">{t('rcloneWizard.step3Hint')}</p>

        <!-- Summary -->
        <dl class="divide-y divide-white/8 overflow-hidden rounded-xl border border-white/10 bg-zinc-900/65 text-xs">
          <div class="flex flex-col gap-1 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
            <dt class="shrink-0 font-medium text-zinc-400">{t('rcloneWizard.summary.provider')}</dt>
            <dd class="flex items-center gap-2 font-semibold text-zinc-100">
              <Icon name={providerMeta.icon} size={14} class="text-emerald-400" />
              <span>{t(providerMeta.titleKey)}</span>
            </dd>
          </div>

          {#if providerMeta.needsConfig}
            <div class="flex flex-col gap-1 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
              <dt class="shrink-0 font-medium text-zinc-400">{t('rcloneWizard.summary.remoteName')}</dt>
              <dd class="font-mono break-all text-zinc-100">{remoteName.trim()}</dd>
            </div>
            <div class="flex flex-col gap-1 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
              <dt class="shrink-0 font-medium text-zinc-400">{t('rcloneWizard.summary.destination')}</dt>
              <dd class="font-mono break-all text-emerald-300">{destinationSummary}</dd>
            </div>
            <div class="flex flex-col gap-1 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
              <dt class="shrink-0 font-medium text-zinc-400">{t('rcloneWizard.summary.configPath')}</dt>
              <dd class="font-mono break-all text-zinc-200">{configPath.trim()}</dd>
            </div>
            {#if (providerMeta.id === 's3' || providerMeta.id === 's3compat') && currentOptions.region.trim()}
              <div class="flex flex-col gap-1 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
                <dt class="shrink-0 font-medium text-zinc-400">{t('rcloneWizard.summary.region')}</dt>
                <dd class="font-mono break-all text-zinc-200">{currentOptions.region.trim()}</dd>
              </div>
            {/if}
            {#if providerMeta.id === 's3compat' && currentOptions.force_path_style}
              <div class="flex flex-col gap-1 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
                <dt class="shrink-0 font-medium text-zinc-400">
                  {t('rcloneWizard.summary.forcePathStyle')}
                </dt>
                <dd class="text-zinc-200">{t('rcloneWizard.summary.forcePathStyleOn')}</dd>
              </div>
            {/if}
            {#if providerMeta.id === 'onedrive' && driveTypeSummaryLabel}
              <div class="flex flex-col gap-1 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
                <dt class="shrink-0 font-medium text-zinc-400">
                  {t('rcloneWizard.summary.driveType')}
                </dt>
                <dd class="text-zinc-200">{driveTypeSummaryLabel}</dd>
              </div>
            {/if}
            {#if providerMeta.id === 'webdav' && vendorSummaryLabel}
              <div class="flex flex-col gap-1 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
                <dt class="shrink-0 font-medium text-zinc-400">
                  {t('rcloneWizard.summary.vendor')}
                </dt>
                <dd class="text-zinc-200">{vendorSummaryLabel}</dd>
              </div>
            {/if}
          {:else}
            <div class="flex flex-col gap-1 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
              <dt class="shrink-0 font-medium text-zinc-400">{t('rcloneWizard.summary.localDir')}</dt>
              <dd class="font-mono break-all text-emerald-300">{destinationSummary}</dd>
            </div>
            <div class="flex flex-col gap-1 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
              <dt class="shrink-0 font-medium text-zinc-400">{t('rcloneWizard.summary.configPath')}</dt>
              <dd class="text-zinc-300">{t('rcloneWizard.summary.configModeNone')}</dd>
            </div>
          {/if}
        </dl>

        <!-- Secrets hidden note -->
        <div class="flex items-start gap-2.5 rounded-xl border border-white/10 bg-zinc-950/60 px-3.5 py-2.5 text-xs leading-relaxed text-zinc-400">
          <Icon name="lock" size={14} class="mt-0.5 shrink-0 text-amber-400" />
          <p class="min-w-0">{t('rcloneWizard.summary.secretsHiddenNote')}</p>
        </div>

        <!-- Enable cloud switch -->
        <div class="flex flex-col gap-3 rounded-xl border border-white/10 bg-zinc-950/55 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
          <div class="min-w-0 space-y-0.5">
            <label for="rw-enable-cloud" class="block text-sm font-medium text-zinc-200">
              {t('rcloneWizard.enableCloud.label')}
            </label>
            <p id="rw-enable-cloud-help" class="text-xs leading-relaxed text-zinc-400">
              {t('rcloneWizard.enableCloud.desc')}
            </p>
            {#if !canEnableCloud}
              <p class="text-xs font-medium text-amber-300">
                {t('rcloneWizard.enableCloud.requiresRecordingHint')}
              </p>
            {/if}
          </div>
          <div class="flex shrink-0 items-center gap-2">
            <Toggle
              id="rw-enable-cloud"
              checked={effectiveEnableCloud}
              disabled={busy || !canEnableCloud}
              label={t('rcloneWizard.enableCloud.label')}
              ariaDescribedby="rw-enable-cloud-help"
              onchange={(next) => {
                if (canEnableCloud) enableCloud = next;
              }}
            />
            <span
              class={`min-w-[3.2rem] text-xs font-medium ${
                effectiveEnableCloud ? 'text-emerald-300' : 'text-zinc-400'
              }`}
            >
              {effectiveEnableCloud ? t('common.enabled') : t('common.disabled')}
            </span>
          </div>
        </div>

        <!-- Test status & hints -->
        <div class="space-y-2.5">
          <p class="text-xs leading-relaxed text-zinc-400">{t('rcloneWizard.testHint')}</p>

          {#if activeTestResult?.ok}
            <div
              role="status"
              class="flex items-start gap-2.5 rounded-xl border border-emerald-500/35 bg-emerald-500/12 px-4 py-3 text-xs text-emerald-100"
            >
              <Icon name="check" size={16} class="mt-0.5 shrink-0 text-emerald-400" />
              <div class="min-w-0 space-y-1">
                <div class="font-semibold text-emerald-200">
                  {t('rcloneWizard.testSuccessTitle')}
                </div>
                <p class="font-mono break-words whitespace-pre-wrap text-emerald-100/90">
                  {activeTestResult.message || t('rcloneWizard.testDefaultSuccess')}
                </p>
              </div>
            </div>
          {:else if activeTestResult && !activeTestResult.ok}
            <div
              role="alert"
              class="flex items-start gap-2.5 rounded-xl border border-rose-500/35 bg-rose-500/10 px-4 py-3 text-xs text-rose-100"
            >
              <Icon name="alert" size={16} class="mt-0.5 shrink-0 text-rose-400" />
              <div class="min-w-0 space-y-1">
                <div class="font-semibold text-rose-200">
                  {t('rcloneWizard.testFailedTitle')}
                </div>
                <p class="font-mono break-words whitespace-pre-wrap text-rose-200/95">
                  {activeTestResult.error || t('rcloneWizard.testFailedGeneric')}
                </p>
              </div>
            </div>
          {:else if activeTestError}
            <div
              role="alert"
              class="flex items-start gap-2.5 rounded-xl border border-amber-500/35 bg-amber-500/10 px-4 py-3 text-xs text-amber-100"
            >
              <Icon name="alert" size={16} class="mt-0.5 shrink-0 text-amber-400" />
              <div class="min-w-0 space-y-1">
                <div class="font-semibold text-amber-200">
                  {t('rcloneWizard.testFailedTitle')}
                </div>
                <p class="break-words whitespace-pre-wrap text-amber-100/95">{activeTestError}</p>
              </div>
            </div>
          {:else}
            <div class="flex items-center gap-2 rounded-xl border border-white/8 bg-zinc-900/60 px-3.5 py-2.5 text-xs text-zinc-400">
              <Icon name="info" size={14} class="shrink-0 text-zinc-500" />
              <span>{t('rcloneWizard.testRequiredHint')}</span>
            </div>
          {/if}

          {#if applyError}
            <div
              role="alert"
              tabindex="-1"
              data-rclone-wizard-apply-error
              class="flex items-start gap-2.5 rounded-xl border border-rose-500/40 bg-rose-500/12 px-4 py-3 text-xs text-rose-100 focus:outline-none focus-visible:ring-2 focus-visible:ring-rose-400"
            >
              <Icon name="alert" size={16} class="mt-0.5 shrink-0 text-rose-400" />
              <span class="min-w-0 break-words whitespace-pre-wrap">{applyError}</span>
            </div>
          {/if}
        </div>
      </div>
    {/if}
  </div>

  {#snippet footer()}
    <div class="flex w-full flex-col-reverse gap-2 sm:flex-row sm:items-center sm:justify-between">
      {#if step === 1}
        <button
          type="button"
          onclick={handleClose}
          class="inline-flex min-h-[40px] cursor-pointer items-center justify-center rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70"
        >
          {t('common.cancel')}
        </button>
        <button
          type="button"
          disabled={!selectedProvider}
          onclick={() => goToStep(2)}
          class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1.5 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:cursor-not-allowed disabled:opacity-50"
        >
          <span>{t('rcloneWizard.next')}</span>
          <Icon name="chevron-right" size={16} />
        </button>
      {:else if step === 2}
        <div class="flex items-center gap-2">
          <button
            type="button"
            disabled={busy}
            onclick={handleClose}
            class="inline-flex min-h-[40px] flex-1 cursor-pointer items-center justify-center rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-300 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-50 sm:flex-none"
          >
            {t('common.cancel')}
          </button>
          <button
            type="button"
            disabled={busy}
            onclick={() => goToStep(1)}
            class="inline-flex min-h-[40px] flex-1 cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-50 sm:flex-none"
          >
            <Icon name="chevron-left" size={16} />
            <span>{t('rcloneWizard.back')}</span>
          </button>
        </div>
        <button
          type="button"
          disabled={busy}
          onclick={() => void advanceFromStep2()}
          class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1.5 rounded-xl bg-emerald-500 px-4 text-sm font-semibold text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:cursor-not-allowed disabled:opacity-50"
        >
          <span>{t('rcloneWizard.next')}</span>
          <Icon name="chevron-right" size={16} />
        </button>
      {:else}
        <div class="flex items-center gap-2">
          <button
            type="button"
            disabled={busy}
            onclick={handleClose}
            class="inline-flex min-h-[40px] flex-1 cursor-pointer items-center justify-center rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-300 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-50 sm:flex-none"
          >
            {t('common.cancel')}
          </button>
          <button
            type="button"
            disabled={busy}
            onclick={() => goToStep(2)}
            class="inline-flex min-h-[40px] flex-1 cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/10 bg-zinc-900 px-4 text-sm font-medium text-zinc-200 transition-colors hover:border-white/20 hover:bg-zinc-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-50 sm:flex-none"
          >
            <Icon name="chevron-left" size={16} />
            <span>{t('rcloneWizard.back')}</span>
          </button>
        </div>

        <div class="flex flex-col gap-2 sm:flex-row sm:items-center">
          <button
            type="button"
            disabled={busy || !step2Valid}
            onclick={() => void handleTestConnection()}
            class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1.5 rounded-xl border border-white/15 bg-zinc-800 px-4 text-sm font-medium whitespace-nowrap text-zinc-100 transition-colors hover:border-white/25 hover:bg-zinc-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400/70 disabled:cursor-not-allowed disabled:opacity-50"
          >
            <Icon name={testing ? 'spinner' : 'send'} size={15} />
            <span>{testing ? t('rcloneWizard.testingBtn') : t('rcloneWizard.testBtn')}</span>
          </button>

          <button
            type="button"
            disabled={!canApply}
            onclick={() => void handleApply()}
            class="inline-flex min-h-[40px] cursor-pointer items-center justify-center gap-1.5 rounded-xl bg-emerald-500 px-4 text-sm font-semibold whitespace-nowrap text-zinc-950 transition-colors hover:bg-emerald-400 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-emerald-400 disabled:cursor-not-allowed disabled:opacity-50"
          >
            {#if applying}
              <Icon name="spinner" size={15} />
            {:else}
              <Icon name="check" size={15} />
            {/if}
            <span>{applying ? t('rcloneWizard.applyingBtn') : t('rcloneWizard.applyBtn')}</span>
          </button>
        </div>
      {/if}
    </div>
  {/snippet}
</Modal>
