import { ApiError } from './api';
import { t } from './i18n/index.svelte';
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
 * Detect whether a platform authenticator (e.g. Windows Hello, Touch ID, Face ID)
 * is available. Always returns false when unsupported or when the check fails.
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
 * Extract a short technical detail from a DOMException (e.g. `NotAllowedError: ...`)
 * to show beneath the error message. Returns null for non-DOMExceptions or empty text.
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
    throw new Error(t('webauthn.registrationCredentialMissing'));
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
    throw new Error(t('webauthn.assertionCredentialMissing'));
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
      return t('webauthn.login.failed401');
    }
    if (err.status === 403) {
      if (err.message === 'account is disabled') {
        return t('webauthn.login.accountDisabled');
      }
      return err.message || t('webauthn.originDenied');
    }
    if (err.status === 429) {
      return t('webauthn.rateLimited');
    }
    if (err.status === 400) {
      if (/host|domain|relying party/i.test(err.message)) {
        return t('webauthn.hostUnsupported');
      }
      return t('webauthn.login.invalidOrExpired');
    }
    return err.message || t('webauthn.login.failed');
  }
  if (err instanceof DOMException) {
    if (err.name === 'NotAllowedError' || err.name === 'AbortError') {
      if (platformAvailable === false) {
        return t('webauthn.login.notAllowedNoPlatform');
      }
      return t('webauthn.login.notAllowed');
    }
    if (err.name === 'SecurityError') {
      return t('webauthn.login.securityError');
    }
    return err.message || t('webauthn.login.failed');
  }
  if (err instanceof Error && err.message) {
    return err.message;
  }
  return t('webauthn.login.failed');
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
          return t('webauthn.register.invalidPassword');
        }
        return err.message || t('webauthn.originDenied');
      }
      if (err.status === 409) {
        return t('webauthn.register.limitReached');
      }
      if (err.status === 429) {
        return t('webauthn.rateLimited');
      }
      if (err.status === 400) {
        return t('webauthn.hostUnsupported');
      }
    }
    if (stage === 'finish') {
      if (err.status === 409) {
        return t('webauthn.register.duplicate');
      }
      if (err.status === 400) {
        return t('webauthn.register.invalidOrExpired');
      }
      if (err.status === 429) {
        return t('webauthn.rateLimited');
      }
    }
    return err.message || t('webauthn.register.failed');
  }
  if (err instanceof DOMException) {
    if (err.name === 'InvalidStateError') {
      return t('webauthn.register.duplicate');
    }
    if (err.name === 'NotAllowedError' || err.name === 'AbortError') {
      if (platformAvailable === false) {
        return t('webauthn.register.notAllowedNoPlatform');
      }
      return t('webauthn.register.notAllowed');
    }
    if (err.name === 'SecurityError') {
      return t('webauthn.register.securityError');
    }
    return err.message || t('webauthn.register.failed');
  }
  if (err instanceof Error && err.message) {
    return err.message;
  }
  return t('webauthn.register.failed');
}
