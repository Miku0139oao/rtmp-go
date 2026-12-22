import { ApiError } from './api';
import type {
  PasskeyAssertionCredentialJSON,
  PasskeyCredentialDescriptorJSON,
  PasskeyRegistrationCredentialJSON,
  PublicKeyCredentialCreationOptionsJSON,
  PublicKeyCredentialRequestOptionsJSON
} from './types';

export function isPasskeySupported(): boolean {
  return (
    typeof window !== 'undefined' &&
    typeof window.PublicKeyCredential !== 'undefined' &&
    typeof navigator !== 'undefined' &&
    typeof navigator.credentials !== 'undefined' &&
    typeof navigator.credentials.create === 'function' &&
    typeof navigator.credentials.get === 'function'
  );
}

/**
 * 偵測此裝置是否具備可用的平台驗證器（如 Windows Hello、Touch ID、Face ID）。
 * 若環境不支援或查詢失敗，一律回傳 false。
 */
export async function isPlatformAuthenticatorAvailable(): Promise<boolean> {
  if (
    typeof window === 'undefined' ||
    typeof window.PublicKeyCredential === 'undefined' ||
    typeof window.PublicKeyCredential.isUserVerifyingPlatformAuthenticatorAvailable !== 'function'
  ) {
    return false;
  }
  try {
    return Boolean(
      await window.PublicKeyCredential.isUserVerifyingPlatformAuthenticatorAvailable()
    );
  } catch {
    return false;
  }
}

/**
 * 從 DOMException 擷取簡短技術細節（例如 `NotAllowedError: ...`），供錯誤訊息下方顯示。
 * 非 DOMException 或內容為空時回傳 null。
 */
export function getPasskeyErrorDetail(err: unknown): string | null {
  if (!(err instanceof DOMException)) {
    return null;
  }
  const name = err.name.trim();
  const message = err.message.trim();
  const detail = message ? (name ? `${name}: ${message}` : message) : name;
  return detail || null;
}

export function base64UrlToBuffer(value: string): ArrayBuffer {
  const normalized = value.replace(/-/g, '+').replace(/_/g, '/');
  const padded = normalized + '='.repeat((4 - (normalized.length % 4)) % 4);
  const binary = atob(padded);
  const buffer = new ArrayBuffer(binary.length);
  const bytes = new Uint8Array(buffer);
  for (let i = 0; i < binary.length; i += 1) {
    bytes[i] = binary.charCodeAt(i);
  }
  return buffer;
}

export function bufferToBase64Url(input: ArrayBuffer | ArrayBufferView): string {
  const bytes =
    input instanceof ArrayBuffer
      ? new Uint8Array(input)
      : new Uint8Array(input.buffer, input.byteOffset, input.byteLength);
  let binary = '';
  for (let i = 0; i < bytes.length; i += 1) {
    binary += String.fromCharCode(bytes[i]);
  }
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

function toCredentialDescriptor(
  descriptor: PasskeyCredentialDescriptorJSON
): PublicKeyCredentialDescriptor {
  const result: PublicKeyCredentialDescriptor = {
    type: descriptor.type,
    id: base64UrlToBuffer(descriptor.id)
  };
  if (Array.isArray(descriptor.transports) && descriptor.transports.length > 0) {
    result.transports = descriptor.transports as AuthenticatorTransport[];
  }
  return result;
}

export async function createPasskeyCredential(
  options: PublicKeyCredentialCreationOptionsJSON
): Promise<PasskeyRegistrationCredentialJSON> {
  const { challenge, user, excludeCredentials, ...rest } = options;
  const publicKey: PublicKeyCredentialCreationOptions = {
    ...(rest as Omit<
      PublicKeyCredentialCreationOptions,
      'challenge' | 'user' | 'excludeCredentials'
    >),
    challenge: base64UrlToBuffer(challenge),
    user: {
      ...user,
      id: base64UrlToBuffer(user.id)
    }
  };
  if (Array.isArray(excludeCredentials) && excludeCredentials.length > 0) {
    publicKey.excludeCredentials = excludeCredentials.map(toCredentialDescriptor);
  }

  const rawCredential = await navigator.credentials.create({ publicKey });
  if (!(rawCredential instanceof PublicKeyCredential)) {
    throw new Error('未能取得 Passkey 註冊憑證，請再試一次。');
  }
  const response = rawCredential.response as AuthenticatorAttestationResponse;
  const serialized: PasskeyRegistrationCredentialJSON = {
    id: rawCredential.id,
    rawId: bufferToBase64Url(rawCredential.rawId),
    type: rawCredential.type,
    response: {
      clientDataJSON: bufferToBase64Url(response.clientDataJSON),
      attestationObject: bufferToBase64Url(response.attestationObject),
      transports: typeof response.getTransports === 'function' ? response.getTransports() : []
    },
    clientExtensionResults: rawCredential.getClientExtensionResults(),
    authenticatorAttachment: rawCredential.authenticatorAttachment ?? undefined
  };
  return serialized;
}

export async function getPasskeyAssertion(
  options: PublicKeyCredentialRequestOptionsJSON
): Promise<PasskeyAssertionCredentialJSON> {
  const { challenge, allowCredentials, ...rest } = options;
  const publicKey: PublicKeyCredentialRequestOptions = {
    ...(rest as Omit<PublicKeyCredentialRequestOptions, 'challenge' | 'allowCredentials'>),
    challenge: base64UrlToBuffer(challenge)
  };
  if (Array.isArray(allowCredentials) && allowCredentials.length > 0) {
    publicKey.allowCredentials = allowCredentials.map(toCredentialDescriptor);
  }

  const rawCredential = await navigator.credentials.get({ publicKey });
  if (!(rawCredential instanceof PublicKeyCredential)) {
    throw new Error('未能取得 Passkey 驗證憑證，請再試一次。');
  }
  const response = rawCredential.response as AuthenticatorAssertionResponse;
  const serializedResponse: PasskeyAssertionCredentialJSON['response'] = {
    clientDataJSON: bufferToBase64Url(response.clientDataJSON),
    authenticatorData: bufferToBase64Url(response.authenticatorData),
    signature: bufferToBase64Url(response.signature)
  };
  if (response.userHandle && response.userHandle.byteLength > 0) {
    serializedResponse.userHandle = bufferToBase64Url(response.userHandle);
  }

  return {
    id: rawCredential.id,
    rawId: bufferToBase64Url(rawCredential.rawId),
    type: rawCredential.type,
    response: serializedResponse,
    clientExtensionResults: rawCredential.getClientExtensionResults()
  };
}

export function getPasskeyLoginErrorMessage(err: unknown, platformAvailable = true): string {
  if (err instanceof ApiError) {
    if (err.status === 401) {
      return 'Passkey 驗證失敗，請再試一次。';
    }
    if (err.status === 403) {
      if (err.message === 'account is disabled') {
        return '此帳號已被停用，請聯絡系統管理員。';
      }
      return err.message || '目前網址或代理設定不允許 Passkey 請求，請重新整理再試一次。';
    }
    if (err.status === 429) {
      return '嘗試次數過多，請稍後再試。';
    }
    if (err.status === 400) {
      if (/host|domain|relying party/i.test(err.message)) {
        return '目前網址不支援 Passkey，請改用 HTTPS 網域或 localhost 開啟。';
      }
      return 'Passkey 請求無效或已逾時，請重新整理後再試一次。';
    }
    return err.message || 'Passkey 登入失敗，請再試一次。';
  }
  if (err instanceof DOMException) {
    if (err.name === 'NotAllowedError' || err.name === 'AbortError') {
      if (platformAvailable === false) {
        return '此裝置未設定 Windows Hello、指紋或臉部辨識等平台驗證器，或驗證已取消／逾時。請改用「手機或平板」或安全金鑰，或改用帳號密碼登入。';
      }
      return '已取消 Passkey 登入或驗證逾時，請再試一次。';
    }
    if (err.name === 'SecurityError') {
      return '目前連線環境不允許使用 Passkey（請使用 HTTPS 或 localhost）。';
    }
    return err.message || 'Passkey 登入失敗，請再試一次。';
  }
  if (err instanceof Error && err.message) {
    return err.message;
  }
  return 'Passkey 登入失敗，請再試一次。';
}

export function getPasskeyRegisterErrorMessage(
  err: unknown,
  stage: 'begin' | 'ceremony' | 'finish',
  platformAvailable = true
): string {
  if (err instanceof ApiError) {
    if (stage === 'begin') {
      if (err.status === 403) {
        if (err.message === 'invalid password') {
          return '目前密碼不正確，請重新輸入。';
        }
        return err.message || '目前網址或代理設定不允許 Passkey 請求，請重新整理再試一次。';
      }
      if (err.status === 409) {
        return '已達 Passkey 數量上限（20 個），請先刪除不用的 Passkey。';
      }
      if (err.status === 429) {
        return '嘗試次數過多，請稍後再試。';
      }
      if (err.status === 400) {
        return '目前網址不支援 Passkey，請改用 HTTPS 網域或 localhost 開啟。';
      }
    }
    if (stage === 'finish') {
      if (err.status === 409) {
        return '此裝置的 Passkey 已經註冊過了。';
      }
      if (err.status === 400) {
        return '驗證已逾時或資料無效，請重新再試一次。';
      }
      if (err.status === 429) {
        return '嘗試次數過多，請稍後再試。';
      }
    }
    return err.message || '新增 Passkey 失敗，請再試一次。';
  }
  if (err instanceof DOMException) {
    if (err.name === 'InvalidStateError') {
      return '此裝置的 Passkey 已經註冊過了。';
    }
    if (err.name === 'NotAllowedError' || err.name === 'AbortError') {
      if (platformAvailable === false) {
        return '此裝置未設定 Windows Hello、指紋或臉部辨識等平台驗證器，或驗證已取消／逾時。請在瀏覽器視窗選擇「使用手機或平板」掃描 QR 碼、改用安全金鑰，或先到系統設定啟用 Windows Hello 後再試。';
      }
      return '已取消新增 Passkey 或驗證逾時。請在瀏覽器視窗完成驗證；若沒有可用的驗證器，可改用「手機或平板」或安全金鑰。';
    }
    if (err.name === 'SecurityError') {
      return '目前連線環境不允許新增 Passkey（請使用 HTTPS 或 localhost）。';
    }
    return err.message || '新增 Passkey 失敗，請再試一次。';
  }
  if (err instanceof Error && err.message) {
    return err.message;
  }
  return '新增 Passkey 失敗，請再試一次。';
}
