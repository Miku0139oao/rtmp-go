function normalizePath(raw: string): string {
  const pathOnly = raw.split('?')[0]?.split('#')[0] ?? '/';
  if (pathOnly.length > 1 && pathOnly.endsWith('/')) {
    return pathOnly.slice(0, -1);
  }
  return pathOnly || '/';
}

class RouterStore {
  path = $state<string>(typeof window !== 'undefined' ? normalizePath(window.location.pathname) : '/');
  private initialized = false;
  private onPopState = () => {
    this.path = normalizePath(window.location.pathname);
  };

  init(): void {
    if (this.initialized || typeof window === 'undefined') return;
    this.initialized = true;
    this.path = normalizePath(window.location.pathname);
    window.addEventListener('popstate', this.onPopState);
  }

  destroy(): void {
    if (!this.initialized || typeof window === 'undefined') return;
    window.removeEventListener('popstate', this.onPopState);
    this.initialized = false;
  }

  navigate(target: string, options: { replace?: boolean } = {}): void {
    const normalized = normalizePath(target);
    if (typeof window === 'undefined') {
      this.path = normalized;
      return;
    }
    if (options.replace) {
      if (this.path !== normalized || normalizePath(window.location.pathname) !== normalized) {
        window.history.replaceState({}, '', normalized);
      }
    } else if (this.path !== normalized) {
      window.history.pushState({}, '', normalized);
    }
    this.path = normalized;
    window.scrollTo({ top: 0, behavior: 'auto' });
  }
}

export const router = new RouterStore();
