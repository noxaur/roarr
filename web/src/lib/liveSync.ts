import type { ActivityItem, AppStatus, LibraryItem, VerifyRecord } from "./api";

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

export type LiveMessage = LibraryMessage | FeedMessage;

export type SyncStatus = "connecting" | "live" | "backoff";

export interface SocketLike {
  onopen: (() => void) | null;
  onmessage: ((e: { data: unknown }) => void) | null;
  onclose: (() => void) | null;
  onerror: (() => void) | null;
  close(): void;
}

const sortKey = (i: LibraryItem) => `${i.sortTitle || i.title}\0${i.kind}`;

/** The order the server sends: by display title, then kind. */
export function sortLibrary(items: LibraryItem[]): LibraryItem[] {
  return [...items].sort((a, b) => {
    const ka = sortKey(a);
    const kb = sortKey(b);
    return ka < kb ? -1 : ka > kb ? 1 : 0;
  });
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
      const items = new Map(state.items.map((i) => [i.key, i]));
      for (const item of msg.upsert) items.set(item.key, item);
      for (const key of msg.remove) items.delete(key);
      return {
        state: { etag: msg.etag, items: sortLibrary([...items.values()]), errors: msg.errors ?? state.errors },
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
  return `${proto}//${location.host}/api/live?since=${encodeURIComponent(since)}`;
}

export interface LiveSyncOptions {
  initial: SyncState;
  onState: (state: SyncState) => void;
  /** A server answer that confirms or replaces the held copy. */
  onSync?: (state: SyncState) => void;
  onActivity?: (items: ActivityItem[], errors: Record<string, string>) => void;
  onVerify?: (items: VerifyRecord[]) => void;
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

  /** A local edit. It no longer matches any server etag, so the next patch or connect replaces the whole copy. */
  patch(keys: Iterable<string>, patch: Partial<LibraryItem>) {
    const ks = new Set(keys);
    this.state = { ...this.state, etag: "", items: this.state.items.map((i) => (ks.has(i.key) ? { ...i, ...patch } : i)) };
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
    socket.onclose = () => {
      if (gen === this.generation) this.drop();
    };
    socket.onerror = () => {
      if (gen === this.generation) this.drop();
    };
  }

  private receive(data: unknown) {
    let msg: LiveMessage;
    try {
      msg = JSON.parse(String(data)) as LiveMessage;
    } catch {
      return;
    }
    if (!msg || typeof msg.type !== "string") return;
    if (msg.type === "activity") return void this.opts.onActivity?.(msg.items, msg.errors ?? {});
    if (msg.type === "verify") return void this.opts.onVerify?.(msg.items);
    if (msg.type === "status") {
      const { type: _, ...status } = msg;
      return void this.opts.onAppStatus?.(status);
    }
    if (msg.type === "requests") return void this.opts.onRequests?.(msg.pending);
    const result = applyMessage(this.state, msg);
    if (result.resync) {
      this.reconnect();
      return;
    }
    if (result.changed) {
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

  private closeSocket() {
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
