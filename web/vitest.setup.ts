// jsdom 29 no longer ships a Web Storage implementation, and Node's own
// experimental `localStorage` global stays undefined unless the process is
// started with --localstorage-file. Tests need a working storage, so install
// a tiny in-memory one on both globals the code might reach it through.
class MemoryStorage implements Storage {
  private store = new Map<string, string>();
  get length(): number {
    return this.store.size;
  }
  clear(): void {
    this.store.clear();
  }
  getItem(key: string): string | null {
    return this.store.has(key) ? (this.store.get(key) as string) : null;
  }
  key(index: number): string | null {
    return [...this.store.keys()][index] ?? null;
  }
  removeItem(key: string): void {
    this.store.delete(key);
  }
  setItem(key: string, value: string): void {
    this.store.set(key, String(value));
  }
}

const storage = new MemoryStorage();
for (const target of [globalThis, typeof window === "undefined" ? undefined : window]) {
  if (!target) continue;
  Object.defineProperty(target, "localStorage", {
    value: storage,
    writable: true,
    configurable: true,
  });
}
