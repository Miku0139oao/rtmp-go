import { api, ApiError, setUnauthorizedHandler } from '../api';
import type { User } from '../types';
import { router } from './router.svelte';

class AuthStore {
  user = $state<User | null>(null);
  loading = $state(true);
  initialized = $state(false);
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
    try {
      const res = await api.me(true);
      this.user = res.user;
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        this.user = null;
      } else {
        this.user = null;
      }
    } finally {
      this.loading = false;
      this.initialized = true;
    }
  }

  async login(username: string, password: string): Promise<User> {
    const res = await api.login(username, password);
    this.user = res.user;
    this.loading = false;
    this.initialized = true;
    return res.user;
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
