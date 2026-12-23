import { api, ApiError, setUnauthorizedHandler } from '../api';
import { t } from '../i18n/index.svelte';
import type { LoginResponse, User } from '../types';
import { router } from './router.svelte';

class AuthStore {
  user = $state<User | null>(null);
  loading = $state(true);
  initialized = $state(false);
  // initError is set when the initial session check failed for a reason other
  // than 401 (for example the backend is unreachable or returned 5xx). In that
  // case the user is not treated as logged out; the UI offers a retry.
  initError = $state<string | null>(null);
  isAuthenticated = $derived(this.user !== null);
  isAdmin = $derived(this.user?.role === 'admin');

  constructor() {
    setUnauthorizedHandler(() => {
      this.handleUnauthorized();
    });
  }

  async init(): Promise<void> {
    if (this.initialized) return;
    this.loading = true;
    this.initError = null;
    try {
      const res = await api.me(true);
      this.user = res.user;
      this.initialized = true;
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        this.user = null;
        this.initialized = true;
      } else {
        // Network failure or server error: keep the session undecided so the
        // user can retry instead of being bounced to the login screen.
        this.initError =
          err instanceof ApiError && err.message ? err.message : t('errors.network');
      }
    } finally {
      this.loading = false;
    }
  }

  completeLogin(res: LoginResponse): User {
    this.user = res.user;
    this.loading = false;
    this.initialized = true;
    this.initError = null;
    return res.user;
  }

  async login(username: string, password: string): Promise<User> {
    const res = await api.login(username, password);
    return this.completeLogin(res);
  }

  async logout(): Promise<void> {
    try {
      await api.logout();
    } catch {
      // Clear local session regardless of network failure
    } finally {
      this.user = null;
      router.navigate('/login', { replace: true });
    }
  }

  handleUnauthorized(): void {
    const wasLoggedIn = this.user !== null;
    this.user = null;
    this.loading = false;
    this.initialized = true;
    this.initError = null;
    if (router.path !== '/login' || wasLoggedIn) {
      router.navigate('/login', { replace: true });
    }
  }

  syncCurrentUser(updated: User): void {
    if (this.user && this.user.id === updated.id) {
      this.user = updated;
    }
  }
}

export const authStore = new AuthStore();
