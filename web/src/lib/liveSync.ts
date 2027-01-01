import type { ActivityItem, AppStatus, LibraryItem, VerifyRecord } from "./api";
import { forgetTitles } from "./cache";

/** The library as this browser holds it, and the server's version it matches. */
export interface SyncState {
  etag: string;
  items: LibraryItem[];
  errors: Record<string, string>;
}

export type LibraryMessage =
  | { type: "current"; etag: string }
  | { type: "snapshot"; etag: string; items: LibraryItem[]; errors: Record<string, string> }
  | { type: "patch"; from: string; etag: string; upsert: LibraryItem[]; remove: string[]; errors: Record<string, string> };

export type FeedMessage =
  | { type: "activity"; items: ActivityItem[]; errors: Record<string, string> }
  | { type: "verify"; enabled: boolean; items: VerifyRecord[] }
  | ({ type: "status" } & AppStatus)
  | { type: "requests"; pending: number | null };

type LibraryBatch = {
  type: "batch";
  offset: number;
  items: LibraryItem[];
  etag?: string;
  errors?: Record<string, string>;
  from?: string;
  remove?: string[];
};

export type LiveMessage = LibraryMessage | LibraryBatch | FeedMessage | { type: "preview"; items: LibraryItem[] };

export type SyncStatus = "connecting" | "live" | "backoff";

export interface SocketLike {
  onopen: (() => void) | null;
  onmessage: ((e: { data: unknown }) => void) | null;
  onclose: (() => void) | null;
  onerror: (() => void) | null;
  close(): void;
}

const sortKey = (i: LibraryItem) => `${i.sortTitle || i.title}\0${i.kind}`;

/** Both previews and full copies use browser string order (UTF-16), which can differ from Go's UTF-8 order. */
export function sortLibrary(items: LibraryItem[]): LibraryItem[] {
  return [...items].sort((a, b) => {
    const ka = sortKey(a);
    const kb = sortKey(b);
    return ka < kb ? -1 : ka > kb ? 1 : 0;
  });
}

// Match the server's replay limit and bound repeated scans of large ties.
const smallPatchLimit = 32;

// A snapshot can contain duplicate keys. Check once before skipping the map
// that collapses them, then carry that guarantee across immutable updates.
const uniqueLibraries = new WeakSet<LibraryItem[]>();

function hasUniqueKeys(items: LibraryItem[]): boolean {
  if (uniqueLibraries.has(items)) return true;
  const keys = new Set<string>();
  for (const item of items) keys.add(item.key);
  if (keys.size !== items.length) return false;
  uniqueLibraries.add(items);
  return true;
}

function patchItems(items: LibraryItem[], upsert: LibraryItem[], remove: string[]): LibraryItem[] {
  const count = upsert.length + remove.length;
  if (count === 0) return items;
  if (count === 1 && remove.length) {
    const index = items.findIndex((i) => i.key === remove[0]);
    if (index === -1) return items;
    const next = items.slice();
    next.splice(index, 1);
    if (uniqueLibraries.has(items)) uniqueLibraries.add(next);
    return next;
  }

  // A batch that moves any title needs the original order to break ties.
  if (!remove.length && count <= smallPatchLimit) {
    const next = items.slice();
    const single = count === 1;
    if (upsert.every((item) => upsertItem(next, item, single)) && (single || hasUniqueKeys(items))) {
      if (uniqueLibraries.has(items)) uniqueLibraries.add(next);
      return next;
    }
  }

  const byKey = new Map(items.map((i) => [i.key, i]));
  for (const item of upsert) byKey.set(item.key, item);
  for (const key of remove) byKey.delete(key);
  const next = sortLibrary([...byKey.values()]);
  uniqueLibraries.add(next);
  return next;
}

function upsertItem(items: LibraryItem[], item: LibraryItem, allowMove: boolean): boolean {
  // Most updates keep their sort key. Look for the item among just those ties.
  const target = sortKey(item);
  let lo = 0;
  let hi = items.length;
  while (lo < hi) {
    const mid = Math.floor((lo + hi) / 2);
    if (sortKey(items[mid]) < target) lo = mid + 1;
    else hi = mid;
  }
  let end = lo;
  while (end < items.length && sortKey(items[end]) === target) {
    if (items[end].key === item.key) {
      items[end] = item;
      return true;
    }
    end++;
    if (!allowMove && end - lo === smallPatchLimit) return false;
  }
  if (!allowMove) return false;

  // A rename from earlier stays before the ties. Later and new items go after them.
  const old = items.findIndex((i) => i.key === item.key);
  if (old !== -1) items.splice(old, 1);
  items.splice(old !== -1 && old < lo ? lo - 1 : end, 0, item);
  return true;
}

/** Applies one server message. `resync` means the held copy is stale: reconnect with its etag. */
export function applyMessage(state: SyncState, msg: LibraryMessage): { state: SyncState; changed: boolean; resync: boolean } {
  switch (msg.type) {
    case "current":
      return msg.etag === state.etag ? { state, changed: false, resync: false } : { state, changed: false, resync: true };
    case "snapshot":
      return { state: { etag: msg.etag, items: sortLibrary(msg.items), errors: msg.errors ?? {} }, changed: true, resync: false };
    case "patch": {
      if (msg.from !== state.etag) return { state, changed: false, resync: true };
      return {
        state: { etag: msg.etag, items: patchItems(msg.from ? state.items : [], msg.upsert, msg.remove), errors: msg.errors ?? state.errors },
        changed: true,
        resync: false,
      };
    }
    default:
      return { state, changed: false, resync: false };
  }
}

function liveUrl(since: string): string {
  const proto = location.protocol === "https:" ? "wss:" : "ws:";
  return `${proto}//${location.host}/api/live?since=${encodeURIComponent(since)}&stream=1&preview=1`;
}

export interface LiveSyncOptions {
  initial: SyncState;
  onState: (state: SyncState) => void;
  /** A cold shelf can display partial results, but only a complete copy goes to onState. */
  onPreview?: (items: LibraryItem[], singleSource?: boolean) => void;
  /** A server answer that confirms or replaces the held copy. */
  onSync?: (state: SyncState) => void;
  onActivity?: (items: ActivityItem[], errors: Record<string, string>) => void;
  onVerify?: (items: VerifyRecord[], enabled: boolean) => void;
  onAppStatus?: (status: AppStatus) => void;
  /** Pending Seerr requests; null when Seerr is not set up or not answering. */
  onRequests?: (pending: number | null) => void;
  onStatus?: (status: SyncStatus) => void;
  url?: (since: string) => string;
  createSocket?: (url: string) => SocketLike;
}

// One socket: the library as one held copy that resyncs at once when a patch
// does not follow it, and the activity, verify, status and requests feeds as
// they change.
export class LiveSync {
  state: SyncState;
  status: SyncStatus = "connecting";
  private socket: SocketLike | null = null;
  private optimistic?: { base: SyncState; keys: Set<string> };
  private incoming: LibraryItem[] = [];
  private preview: LibraryItem[] = [];
  private previewed = 0;
  private earlyKeys = new Set<string>();
  private generation = 0;
  private delay = 1000;
  private timer: ReturnType<typeof setTimeout> | null = null;
  private stopped = false;
  private readonly opts: LiveSyncOptions;

  constructor(opts: LiveSyncOptions) {
    this.opts = opts;
    this.state = { ...opts.initial, items: sortLibrary(opts.initial.items) };
  }

  start() {
    if (typeof window !== "undefined") {
      addEventListener("online", this.onOnline);
      document.addEventListener("visibilitychange", this.onVisible);
    }
    this.connect();
  }

  destroy() {
    this.stopped = true;
    if (typeof window !== "undefined") {
      removeEventListener("online", this.onOnline);
      document.removeEventListener("visibilitychange", this.onVisible);
    }
    this.clearTimer();
    this.generation++;
    this.closeSocket();
  }

  /** Connects now if a retry is waiting. */
  wake() {
    if (this.status === "backoff") this.connect();
  }

  /** Only the untouched base still matches the server etag. */
  patch(keys: Iterable<string>, patch: Partial<LibraryItem>) {
    const ks = new Set(keys);
    const edited = new Set<string>();
    const edit = (i: LibraryItem) => {
      if (!ks.has(i.key)) return i;
      edited.add(i.key);
      return { ...i, ...patch };
    };
    if (this.preview.length) {
      this.preview = this.preview.map(edit);
      this.opts.onPreview?.(this.preview);
      return;
    }
    const items = this.state.items.map(edit);
    if (!edited.size) return;
    if (this.state.etag) this.optimistic = { base: this.state, keys: edited };
    else if (this.optimistic) {
      for (const key of edited) this.optimistic.keys.add(key);
    }
    this.state = { ...this.state, etag: "", items };
    this.opts.onState(this.state);
  }

  private onOnline = () => this.wake();
  private onVisible = () => {
    if (!document.hidden) this.wake();
  };

  private connect() {
    if (this.stopped) return;
    this.clearTimer();
    this.setStatus("connecting");
    const socket = (this.opts.createSocket ?? ((url: string) => new WebSocket(url) as unknown as SocketLike))(
      (this.opts.url ?? liveUrl)(this.state.etag),
    );
    this.socket = socket;
    const gen = ++this.generation;
    socket.onmessage = (e) => {
      if (gen !== this.generation) return;
      this.receive(e.data);
    };
    socket.onclose = socket.onerror = () => {
      if (gen === this.generation) this.drop();
    };
  }

  private receive(data: unknown) {
    let msg: LiveMessage;
    try {
      msg = JSON.parse(String(data)) as LiveMessage;
    } catch {
      if (this.incoming.length || this.preview.length) this.drop();
      return;
    }
    if (!msg || typeof msg.type !== "string") return;
    if (msg.type === "activity") return void this.opts.onActivity?.(msg.items, msg.errors ?? {});
    if (msg.type === "verify") return void this.opts.onVerify?.(msg.items, msg.enabled);
    if (msg.type === "status") {
      const { type: _, ...status } = msg;
      return void this.opts.onAppStatus?.(status);
    }
    if (msg.type === "requests") return void this.opts.onRequests?.(msg.pending);
    if (msg.type === "preview") {
      if (this.state.etag || this.state.items.length) return;
      if (this.incoming.length || !Array.isArray(msg.items)) return this.drop();
      if (!msg.items.length) forgetTitles();
      this.earlyKeys = new Set(msg.items.map((i) => i.key));
      this.preview = sortLibrary(msg.items);
      this.opts.onPreview?.(this.preview, true);
      return;
    }
    if (msg.type === "batch") {
      if (msg.offset !== this.incoming.length || !Array.isArray(msg.items) || !msg.items.length) return this.drop();
      this.incoming.push(...msg.items);
      if (!msg.etag) {
        // Geometric updates bound the total work of copying and filtering prefixes.
        if (!this.state.etag && !this.state.items.length && this.incoming.length >= 2 * this.preview.length) {
          // The first service's rows can occur anywhere in the sorted stream.
          // Keep their optimistic edits visible without touching the incoming copy.
          let more = this.incoming.slice(this.previewed);
          this.previewed = this.incoming.length;
          if (this.earlyKeys.size) more = more.filter((i) => !this.earlyKeys.has(i.key));
          this.preview = sortLibrary(this.preview.concat(more));
          this.opts.onPreview?.(this.preview);
        }
        return;
      }
      const { etag, errors = {}, from, remove = [] } = msg;
      msg = from
        ? { type: "patch", from, etag, upsert: this.incoming, remove, errors }
        : { type: "snapshot", etag, items: this.incoming, errors };
      this.incoming = [];
    } else if (this.incoming.length) {
      return this.reconnect();
    }
    let base = this.state;
    if (this.optimistic && msg.type === "patch" && msg.from === this.optimistic.base.etag) {
      const { keys } = this.optimistic;
      for (const item of msg.upsert) keys.delete(item.key);
      for (const key of msg.remove) keys.delete(key);
      if (keys.size) return this.reconnect();
      base = this.optimistic.base;
    }
    const result = applyMessage(base, msg);
    if (result.resync) {
      this.reconnect();
      return;
    }
    if (result.changed) {
      // Cached details can predate an edit made locally or while disconnected.
      const replay = this.status === "connecting" && msg.type === "patch" && msg.upsert.length > 0;
      if (this.optimistic || replay || msg.type === "snapshot" || (msg.type === "patch" && (!msg.from || msg.remove.length))) forgetTitles();
      this.optimistic = undefined;
      this.resetPreview();
      this.state = result.state;
      this.opts.onState(this.state);
    }
    this.delay = 1000;
    this.setStatus("live");
    this.opts.onSync?.(this.state);
  }

  private reconnect() {
    this.generation++;
    this.closeSocket();
    this.connect();
  }

  private drop() {
    this.generation++;
    this.closeSocket();
    this.setStatus("backoff");
    const wait = this.delay;
    this.delay = Math.min(this.delay * 2, 30_000);
    this.timer = setTimeout(() => this.connect(), wait);
  }

  private resetPreview() {
    this.preview = [];
    this.previewed = 0;
    this.earlyKeys.clear();
  }

  private closeSocket() {
    this.optimistic = undefined;
    this.incoming = [];
    if (this.preview.length) {
      this.resetPreview();
      this.opts.onPreview?.(this.preview);
    }
    const socket = this.socket;
    this.socket = null;
    if (!socket) return;
    socket.onopen = socket.onmessage = socket.onclose = socket.onerror = null;
    socket.close();
  }

  private clearTimer() {
    if (this.timer !== null) clearTimeout(this.timer);
    this.timer = null;
  }

  private setStatus(status: SyncStatus) {
    if (this.status === status) return;
    this.status = status;
    this.opts.onStatus?.(status);
  }
}
