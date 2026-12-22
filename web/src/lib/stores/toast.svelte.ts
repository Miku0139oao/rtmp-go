export type ToastTone = 'success' | 'error' | 'info' | 'warning';

export interface ToastItem {
  id: number;
  tone: ToastTone;
  message: string;
  duration: number;
}

class ToastStore {
  items = $state<ToastItem[]>([]);
  private nextId = 1;
  private timers = new Map<number, ReturnType<typeof setTimeout>>();

  push(message: string, tone: ToastTone = 'info', duration = 3400): number {
    const id = this.nextId++;
    const item: ToastItem = { id, tone, message, duration };
    this.items = [...this.items.slice(-4), item];

    if (duration > 0) {
      const timer = setTimeout(() => {
        this.dismiss(id);
      }, duration);
      this.timers.set(id, timer);
    }
    return id;
  }

  success(message: string, duration = 3000): number {
    return this.push(message, 'success', duration);
  }

  error(message: string, duration = 4800): number {
    return this.push(message, 'error', duration);
  }

  warning(message: string, duration = 4000): number {
    return this.push(message, 'warning', duration);
  }

  info(message: string, duration = 3200): number {
    return this.push(message, 'info', duration);
  }

  dismiss(id: number): void {
    const timer = this.timers.get(id);
    if (timer) {
      clearTimeout(timer);
      this.timers.delete(id);
    }
    this.items = this.items.filter((item) => item.id !== id);
  }
}

export const toast = new ToastStore();
