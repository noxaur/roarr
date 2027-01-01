import { createContext, startTransition, useCallback, useContext, useEffect, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { api, type ActivityItem, type AppStatus, type Kind, type LibraryItem, type VerifyRecord } from "./api";
import { LiveSync } from "./liveSync";
import { ARR_KEEPERS, appName } from "./keeper";
import { createActivityFeed, downloadGroups } from "./activity";
import { forgetTitles } from "./cache";

export { isActive, needsYou } from "./activity";

interface Store {
  user?: string;
  library: LibraryItem[];
  pinned: Set<string>;
  setPinned: React.Dispatch<React.SetStateAction<Set<string>>>;
  /** What could not be loaded, by upstream; `library` when the library request itself failed. */
  libraryErrors: Record<string, string>;
  /** False while the shelf only has a loading preview. */
  libraryLoaded: boolean;
  reloadLibrary: (hard?: boolean, opts?: { throwOnError: boolean }) => Promise<void>;
  /** Changes titles in the browser at once, before the server confirms. */
  patchLibrary: (keys: Iterable<string>, patch: Partial<LibraryItem>) => void;
  activityFeed: ReturnType<typeof createActivityFeed>;
  reloadActivity: () => void;
  /** Download check records, newest first. */
  verify: VerifyRecord[];
  verifyEnabled?: boolean;
  reloadVerify: () => void;
  /** Pending Seerr requests; null when Seerr is not set up. */
  pendingRequests: number | null;
  /** Who keeps the library, and the settings that follow from it; null until the first answer. */
  appStatus: AppStatus | null;
}

const Ctx = createContext<Store | null>(null);

// A returning visitor gets the app on the first frame. /api/me confirms it.
const ME = "roarr.me";
let session = 0;
export type Me = { authMode: string; authenticated: boolean; user?: string };

export function lastMe(): Me | null {
  try {
    const m = JSON.parse(localStorage.getItem(ME) ?? "null") as Me | null;
    return m?.authenticated ? m : null;
  } catch {
    return null;
  }
}

export function rememberMe({ authMode, authenticated, user }: Me) {
  if (!authenticated) return forgetLocalCopy();
  if (lastMe()?.user !== user) forgetLocalCopy();
  try {
    localStorage.setItem(ME, JSON.stringify({ authMode, authenticated, user }));
  } catch {
    /* blocked */
  }
}

// The last library this browser saw. It paints the shelf on the first frame;
// the live socket then confirms or replaces it.
const SNAPSHOT = "roarr.library";
interface Snapshot {
  etag: string | null;
  items: LibraryItem[];
  errors: Record<string, string>;
}
function readSnapshot(): Snapshot | null {
  try {
    const raw = localStorage.getItem(SNAPSHOT);
    if (!raw) return null;
    const snapshot = JSON.parse(raw) as Snapshot;
    snapshot.items = snapshot.items.filter((item) => item.kind === "tv" || item.kind === "movie");
    return snapshot;
  } catch {
    return null;
  }
}

export function snapshotWriter(user?: string) {
  const owner = session;
  let pending: Snapshot | null = null;
  let quota: { count: number; retryAt: number } | undefined;
  let first = true;
  let changedAt = 0;
  let timer: ReturnType<typeof setTimeout> | undefined;

  // A tab can go idle between every patch. Wait for a quiet spell without
  // moving the deadline for a continuous stream.
  function saveWhenIdle(deadline: number) {
    const wait = Math.min(changedAt + 200, deadline) - performance.now();
    if (wait > 0) timer = setTimeout(() => saveWhenIdle(deadline), Math.ceil(wait));
    else if (window.requestIdleCallback) window.requestIdleCallback(flush, { timeout: 500 });
    else timer = setTimeout(flush);
  }

  function flush() {
    const s = pending;
    pending = null;
    if (!s || owner !== session) return;
    if (quota && s.items.length >= quota.count && Date.now() < quota.retryAt) return;
    // Another tab can switch accounts without ending this store's session.
    const me = lastMe();
    if (!me || me.user !== user) return;
    try {
      localStorage.setItem(SNAPSHOT, JSON.stringify(s));
      quota = undefined;
    } catch (e) {
      // Title count is cheap to check before encoding. Space or metadata can change at the same count.
      if (e instanceof DOMException && e.name === "QuotaExceededError") {
        quota = { count: s.items.length, retryAt: Date.now() + 60_000 };
      }
    }
  }

  return {
    schedule(s: Snapshot) {
      changedAt = performance.now();
      if (!pending) saveWhenIdle(first ? changedAt : changedAt + 2_000);
      first = false;
      pending = s;
    },
    cancel() {
      clearTimeout(timer);
      pending = null;
    },
  };
}

/** Removes what this browser keeps of the account: on sign-out, or when the session ends. */
export function forgetLocalCopy() {
  session++;
  try {
    localStorage.removeItem(SNAPSHOT);
    localStorage.removeItem(ME);
  } catch {
    /* blocked */
  }
}

export function StoreProvider({ children, user }: { children: ReactNode; user?: string }) {
  const [snapshot] = useState(readSnapshot);
  // Undo remains available after leaving the shelf.
  const [pinned, setPinned] = useState<Set<string>>(() => {
    try {
      return new Set(JSON.parse(localStorage.getItem("roarr.pinned") ?? "[]"));
    } catch {
      return new Set();
    }
  });
  const [library, setLibrary] = useState<LibraryItem[]>(() => snapshot?.items ?? []);
  const [libraryErrors, setLibraryErrors] = useState<Record<string, string>>(() => snapshot?.errors ?? {});
  const [libraryLoaded, setLoaded] = useState(!!snapshot);
  const [libraryFailure, setLibraryFailure] = useState("");
  const [disconnected, setDisconnected] = useState(false);
  const [activityFeed] = useState(createActivityFeed);
  const [verifyEnabled, setVerifyEnabled] = useState<boolean>();
  const [verify, setVerify] = useState<VerifyRecord[]>([]);
  const [pendingRequests, setPending] = useState<number | null>(null);
  const [appStatus, setAppStatus] = useState<AppStatus | null>(null);
  const sync = useRef<LiveSync | null>(null);
  const previewLength = useRef(0);

  useEffect(() => {
    try {
      localStorage.setItem("roarr.pinned", JSON.stringify([...pinned]));
    } catch {
      /* private mode */
    }
  }, [pinned]);

  const reloadLibrary = useCallback(async (hard = false, opts?: { throwOnError: boolean }) => {
    try {
      await api.refreshLibrary(hard);
      setLibraryFailure("");
    } catch (e) {
      // Not a skeleton forever: the shelf shows what it has, and why it is not fresh.
      setLibraryFailure(e instanceof Error ? e.message : String(e));
      if (!previewLength.current) setLoaded(true);
      if (opts?.throwOnError) throw e;
    }
  }, []);

  const patchLibrary = useCallback((keys: Iterable<string>, patch: Partial<LibraryItem>) => {
    const s = sync.current;
    if (s) return s.patch(keys, patch);
    const ks = new Set(keys);
    setLibrary((l) => l.map((it) => (ks.has(it.key) ? { ...it, ...patch } : it)));
  }, []);

  // Nudges the server; the new value arrives over the live socket.
  const reloadActivity = useCallback(() => {
    forgetTitles();
    api.refreshActivity().catch(() => {});
  }, []);

  const reloadVerify = useCallback(() => {
    api.refreshVerify().catch(() => {});
  }, []);

  useEffect(() => {
    const writer = snapshotWriter(user);
    let frame: number | undefined;
    const cancelPreview = () => {
      if (frame !== undefined) cancelAnimationFrame(frame);
      frame = undefined;
    };
    const machine = new LiveSync({
      initial: { etag: snapshot?.etag ?? "", items: snapshot?.items ?? [], errors: snapshot?.errors ?? {} },
      onPreview: (items, singleSource) => {
        // A single service's titles can sort anywhere in the combined shelf.
        // Let a combined batch arriving in the same frame take its place.
        const growing = frame === undefined && previewLength.current && items.length > previewLength.current;
        cancelPreview();
        if (singleSource && items.length) {
          frame = requestAnimationFrame(() => {
            frame = undefined;
            setLibrary(items);
          });
        } else if (growing) startTransition(() => setLibrary(items));
        else setLibrary(items);
        previewLength.current = items.length;
        setLoaded(false);
        setLibraryFailure("");
      },
      onState: (s) => {
        cancelPreview();
        setLibrary(s.items);
        setLibraryErrors(s.errors);
        writer.schedule(s);
      },
      onSync: () => {
        previewLength.current = 0;
        setLoaded(true);
        setLibraryFailure("");
      },
      onActivity: activityFeed.update,
      onVerify: (items, enabled) => {
        setVerify(items);
        setVerifyEnabled(enabled);
      },
      onAppStatus: setAppStatus,
      onRequests: setPending,
      onStatus: (status) => {
        if (status === "backoff") {
          setVerifyEnabled(undefined);
          setLoaded(true);
          setDisconnected(true);
        } else if (status === "live") setDisconnected(false);
      },
    });
    sync.current = machine;
    machine.start();
    return () => {
      cancelPreview();
      writer.cancel();
      machine.destroy();
      sync.current = null;
    };
  }, [activityFeed]);

  const failure = disconnected ? "The live library connection is down. Retrying…" : libraryFailure;
  const errors = failure ? { ...libraryErrors, library: failure } : libraryErrors;
  return (
    <Ctx.Provider value={{ user, library, pinned, setPinned, libraryErrors: errors, libraryLoaded, reloadLibrary, patchLibrary, activityFeed, reloadActivity, verify, verifyEnabled, reloadVerify, pendingRequests, appStatus }}>
      {children}
    </Ctx.Provider>
  );
}

export function useStore(): Store {
  const s = useContext(Ctx);
  if (!s) throw new Error("useStore outside provider");
  return s;
}

export function useActivity() {
  const { activityFeed } = useStore();
  return useSyncExternalStore(activityFeed.subscribe, activityFeed.snapshot, activityFeed.snapshot);
}

/** The app that keeps titles of this kind ("Sonarr", "Radarr" or "roarr"), and whether that is roarr. */
export function useKeeper(kind: Kind): { app: string; roarr: boolean } {
  const keepers = useStore().appStatus?.library ?? ARR_KEEPERS;
  return { app: appName(keepers, kind), roarr: keepers[kind] === "roarr" };
}

/** How many things wait on a person: stuck downloads and failed checks. */
export function problemCount(activity: ActivityItem[], verify: VerifyRecord[]): number {
  return downloadGroups(activity, verify).needs;
}
