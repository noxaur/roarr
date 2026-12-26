import { createContext, startTransition, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from "react";
import { api, type ActivityItem, type AppStatus, type Kind, type LibraryItem, type VerifyRecord } from "./api";
import { LiveSync } from "./liveSync";
import { ARR_KEEPERS, appName } from "./keeper";
import { needsYou } from "./activity";
import { isBlocking, orphans } from "./verify";

export { isActive, needsYou } from "./activity";

// App-wide data that many pages share: the library (shipped once, then
// filtered locally), activity for the nav badge, the request count and how
// roarr runs. All of it arrives on the live socket.

interface Store {
  user?: string;
  library: LibraryItem[];
  /** What could not be loaded, by upstream; `library` when the library request itself failed. */
  libraryErrors: Record<string, string>;
  /** False while the shelf only has a loading preview. */
  libraryLoaded: boolean;
  reloadLibrary: (hard?: boolean) => Promise<void>;
  /** Changes titles in the browser at once, before the server confirms. */
  patchLibrary: (keys: Iterable<string>, patch: Partial<LibraryItem>) => void;
  activity: ActivityItem[];
  /** Upstreams whose queue could not be read. */
  activityErrors: Record<string, string>;
  reloadActivity: () => void;
  /** Download check records, newest first. Empty when checks are off. */
  verify: VerifyRecord[];
  reloadVerify: () => void;
  /** Pending Seerr requests; null when Seerr is not set up. */
  pendingRequests: number | null;
  /** Who keeps the library, and the settings that follow from it; null until the first answer. */
  appStatus: AppStatus | null;
}

const Ctx = createContext<Store | null>(null);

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
function writeSnapshot(s: Snapshot) {
  try {
    localStorage.setItem(SNAPSHOT, JSON.stringify(s));
  } catch {
    /* full or blocked: the next visit loads from the network */
  }
}
/** Removes what this browser keeps of the account: on sign-out, or when the session ends. */
export function forgetLocalCopy() {
  try {
    localStorage.removeItem(SNAPSHOT);
    localStorage.removeItem("roarr.me");
  } catch {
    /* blocked */
  }
}

export function StoreProvider({ children, user }: { children: ReactNode; user?: string }) {
  const [snapshot] = useState(readSnapshot);
  const [library, setLibrary] = useState<LibraryItem[]>(() => snapshot?.items ?? []);
  const [libraryErrors, setLibraryErrors] = useState<Record<string, string>>(() => snapshot?.errors ?? {});
  const [libraryLoaded, setLoaded] = useState(!!snapshot);
  const [libraryFailure, setLibraryFailure] = useState("");
  const [activity, setActivity] = useState<ActivityItem[]>([]);
  const [activityErrors, setActivityErrors] = useState<Record<string, string>>({});
  const [verify, setVerify] = useState<VerifyRecord[]>([]);
  const [pendingRequests, setPending] = useState<number | null>(null);
  const [appStatus, setAppStatus] = useState<AppStatus | null>(null);
  const sync = useRef<LiveSync | null>(null);
  const previewLength = useRef(0);

  const reloadLibrary = useCallback(async (hard = false) => {
    try {
      await api.refreshLibrary(hard);
    } catch (e) {
      // Not a skeleton forever: the shelf shows what it has, and why it is not fresh.
      setLibraryFailure(e instanceof Error ? e.message : String(e));
      if (!previewLength.current) setLoaded(true);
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
    api.refreshActivity().catch(() => {});
  }, []);

  const reloadVerify = useCallback(() => {
    api.refreshVerify().catch(() => {});
  }, []);

  useEffect(() => {
    const machine = new LiveSync({
      initial: { etag: snapshot?.etag ?? "", items: snapshot?.items ?? [], errors: snapshot?.errors ?? {} },
      onPreview: (items) => {
        // Show the first screen and edits immediately. A fast finish can
        // supersede work on a larger preview.
        if (previewLength.current && items.length > previewLength.current) startTransition(() => setLibrary(items));
        else setLibrary(items);
        previewLength.current = items.length;
        setLoaded(false);
        setLibraryFailure("");
      },
      onState: (s) => {
        setLibrary(s.items);
        setLibraryErrors(s.errors);
        (window.requestIdleCallback ?? setTimeout)(() => {
          if (sync.current === machine) writeSnapshot(s);
        });
      },
      onSync: () => {
        previewLength.current = 0;
        setLoaded(true);
        setLibraryFailure("");
      },
      onActivity: (items, errors) => {
        setActivity(items);
        setActivityErrors(errors);
      },
      onVerify: (items) => setVerify(items),
      onAppStatus: setAppStatus,
      onRequests: setPending,
      onStatus: (status) => {
        if (status === "backoff") {
          setLoaded(true);
          setLibraryFailure("The live library connection is down; retrying.");
        } else if (status === "live") setLibraryFailure("");
      },
    });
    sync.current = machine;
    machine.start();
    return () => {
      machine.destroy();
      sync.current = null;
    };
  }, []);

  const errors = libraryFailure ? { ...libraryErrors, library: libraryFailure } : libraryErrors;
  return (
    <Ctx.Provider value={{ user, library, libraryErrors: errors, libraryLoaded, reloadLibrary, patchLibrary, activity, activityErrors, reloadActivity, verify, reloadVerify, pendingRequests, appStatus }}>
      {children}
    </Ctx.Provider>
  );
}

export function useStore(): Store {
  const s = useContext(Ctx);
  if (!s) throw new Error("useStore outside provider");
  return s;
}

/** The app that keeps titles of this kind ("Sonarr", "Radarr" or "roarr"), and whether that is roarr. */
export function useKeeper(kind: Kind): { app: string; roarr: boolean } {
  const keepers = useStore().appStatus?.library ?? ARR_KEEPERS;
  return { app: appName(keepers, kind), roarr: keepers[kind] === "roarr" };
}

/** How many things wait on a person: stuck downloads and failed checks. */
export function problemCount(activity: ActivityItem[], verify: VerifyRecord[]): number {
  const failing = new Set(verify.filter(isBlocking).map((r) => r.hash.toLowerCase()));
  const queued = activity.filter((a) => needsYou(a) || (!!a.downloadId && failing.has(a.downloadId.toLowerCase()))).length;
  return queued + orphans(verify, activity).length;
}
