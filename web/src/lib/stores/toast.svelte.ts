export type ToastTone = 'success' | 'error' | 'info' | 'warning';
export type ToastActionTone = 'default' | 'warning' | 'danger';

export interface ToastAction {
  label: string;
  tone?: ToastActionTone;
  ariaLabel?: string;
  /**
   * Runs when the action button is clicked. Throw (or reject) to report that
   * the action failed: the toast then stays visible with its button re-armed so
   * the user can retry. Resolving dismisses the toast.
   */
  run: () => void | Promise<void>;
}

export interface ToastItem {
  id: number;
  tone: ToastTone;
  message: string;
  duration: number;
  action?: ToastAction;
  key?: string;
}

class ToastStore {
  items = $state<ToastItem[]>([]);
  runningActionIds = $state<Record<number, boolean>>({});
  private readonly MAX_TOASTS = 5;
  private nextId = 1;
  private timers = new Map<number, ReturnType<typeof setTimeout>>();
  private timerEndsAt = new Map<number, number>();
  private timerRemaining = new Map<number, number>();
  private pauseCounts = new Map<number, number>();
  private executedActionIds = new Set<number>();
  private returnFocus = new Map<number, HTMLElement | null>();

  push(
    message: string,
    tone: ToastTone = 'info',
    duration = 3400,
    action?: ToastAction,
    key?: string
  ): number {
    if (key) {
      this.dismissByKey(key);
    }
    // Prefer evicting the oldest toast that is neither hovered/focused nor running an action.
    while (this.items.length >= this.MAX_TOASTS) {
      const candidate =
        this.items.find(
          (entry) => !this.pauseCounts.has(entry.id) && !this.runningActionIds[entry.id]
        ) ?? this.items[0];
      this.dismiss(candidate.id);
    }

    const id = this.nextId++;
    const item: ToastItem = { id, tone, message, duration };
    if (action) item.action = action;
    if (key) item.key = key;
    this.items = [...this.items, item];

    if (duration > 0) {
      this.startTimer(id, duration);
    }
    return id;
  }

  success(message: string, duration = 3000, action?: ToastAction, key?: string): number {
    return this.push(message, 'success', duration, action, key);
  }

  error(message: string, duration = 4800, action?: ToastAction, key?: string): number {
    return this.push(message, 'error', duration, action, key);
  }

  warning(message: string, duration = 4000, action?: ToastAction, key?: string): number {
    return this.push(message, 'warning', duration, action, key);
  }

  info(message: string, duration = 3200, action?: ToastAction, key?: string): number {
    return this.push(message, 'info', duration, action, key);
  }

  isRunningAction(id: number): boolean {
    return Boolean(this.runningActionIds[id]);
  }

  rememberReturnFocus(id: number, el: HTMLElement | null): void {
    this.returnFocus.set(id, el);
  }

  /**
   * Holds the auto-dismiss timer while the toast is hovered or focused so an
   * action button cannot vanish under the pointer or keyboard focus. Every
   * pause must be paired with a resume; nested pauses are counted.
   */
  pause(id: number): void {
    const count = (this.pauseCounts.get(id) ?? 0) + 1;
    this.pauseCounts.set(id, count);
    if (count === 1) {
      this.suspendTimer(id);
    }
  }

  resume(id: number): void {
    const count = (this.pauseCounts.get(id) ?? 0) - 1;
    if (count > 0) {
      this.pauseCounts.set(id, count);
      return;
    }
    this.pauseCounts.delete(id);
    const remaining = this.timerRemaining.get(id);
    if (remaining !== undefined) {
      this.startTimer(id, remaining);
    }
  }

  async runAction(id: number): Promise<void> {
    const item = this.items.find((entry) => entry.id === id);
    if (!item?.action) return;
    if (this.runningActionIds[id] || this.executedActionIds.has(id)) return;
    this.executedActionIds.add(id);
    this.runningActionIds = { ...this.runningActionIds, [id]: true };
    this.suspendTimer(id);

    let failed = false;
    try {
      await item.action.run();
    } catch {
      failed = true;
    } finally {
      const next = { ...this.runningActionIds };
      delete next[id];
      this.runningActionIds = next;
    }
    if (!failed) {
      if (!this.items.some((e) => e.id === id)) return;
      this.dismiss(id);
      return;
    }
    // The action reported its own error: keep the toast so the button can be
    // used again and give it a fresh auto-dismiss window if it still exists.
    this.executedActionIds.delete(id);
    if (!this.items.some((e) => e.id === id)) return;
    if (item.duration > 0) {
      this.timerRemaining.set(id, item.duration);
      if (!this.pauseCounts.has(id)) {
        this.startTimer(id, item.duration);
      }
    }
  }

  dismiss(id: number): void {
    let shouldRestoreFocus = false;
    if (typeof document !== 'undefined') {
      const node = document.querySelector(`[data-toast-item="${id}"]`);
      shouldRestoreFocus = Boolean(
        node && document.activeElement && node.contains(document.activeElement)
      );
    }
    const returnEl = this.returnFocus.get(id) ?? null;
    this.returnFocus.delete(id);

    this.clearTimer(id);
    this.pauseCounts.delete(id);
    this.executedActionIds.delete(id);
    if (this.runningActionIds[id]) {
      const next = { ...this.runningActionIds };
      delete next[id];
      this.runningActionIds = next;
    }
    this.items = this.items.filter((item) => item.id !== id);

    if (shouldRestoreFocus && typeof document !== 'undefined') {
      if (returnEl?.isConnected) {
        returnEl.focus({ preventScroll: true });
      } else {
        document.querySelector<HTMLElement>('main')?.focus({ preventScroll: true });
      }
    }
  }

  dismissByKey(key: string): void {
    const ids = this.items.filter((entry) => entry.key === key).map((entry) => entry.id);
    for (const id of ids) {
      this.dismiss(id);
    }
  }

  reset(): void {
    for (const timer of this.timers.values()) {
      clearTimeout(timer);
    }
    this.timers.clear();
    this.timerEndsAt.clear();
    this.timerRemaining.clear();
    this.pauseCounts.clear();
    this.executedActionIds.clear();
    this.returnFocus.clear();
    this.runningActionIds = {};
    this.items = [];
  }

  private startTimer(id: number, delayMs: number): void {
    this.clearTimer(id);
    this.timerEndsAt.set(id, Date.now() + delayMs);
    const timer = setTimeout(() => {
      this.timers.delete(id);
      this.dismiss(id);
    }, Math.max(0, delayMs));
    this.timers.set(id, timer);
  }

  private suspendTimer(id: number): void {
    const timer = this.timers.get(id);
    if (!timer) return;
    clearTimeout(timer);
    this.timers.delete(id);
    const endsAt = this.timerEndsAt.get(id);
    this.timerEndsAt.delete(id);
    if (endsAt !== undefined) {
      this.timerRemaining.set(id, Math.max(0, endsAt - Date.now()));
    }
  }

  private clearTimer(id: number): void {
    const timer = this.timers.get(id);
    if (timer) {
      clearTimeout(timer);
      this.timers.delete(id);
    }
    this.timerEndsAt.delete(id);
    this.timerRemaining.delete(id);
  }
}

export const toast = new ToastStore();
