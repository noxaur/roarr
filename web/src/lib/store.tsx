import { createContext, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from "react";
import { api, type ActivityItem, type AppStatus, type Kind, type LibraryItem, type VerifyRecord } from "./api";
import { LibrarySync } from "./librarySync";
import { ARR_KEEPERS, appName } from "./keeper";
import { needsYou } from "./activity";
import { isBlocking, orphans } from "./verify";

export { isActive, needsYou } from "./activity";

// App-wide data that many pages share: the library (shipped once, then
// filtered locally), activity for the nav badge, and the request count.

interface Store {
  user?: string;
  library: LibraryItem[];
  /** What could not be loaded, by upstream; `library` when the library request itself failed. */
  libraryErrors: Record<string, string>;
  /** False until the first answer, good or bad. */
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
  reloadRequests: () => void;
  /** Who keeps the library, and the settings that follow from it; null until the first answer. */
  appStatus: AppStatus | null;
  reloadStatus: () => void;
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
    return raw ? (JSON.parse(raw) as Snapshot) : null;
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

const snapshot = readSnapshot();

export function StoreProvider({ children, user }: { children: ReactNode; user?: string }) {
  const [library, setLibrary] = useState<LibraryItem[]>(() => snapshot?.items ?? []);
  const [libraryErrors, setLibraryErrors] = useState<Record<string, string>>(() => snapshot?.errors ?? {});
  const [libraryLoaded, setLoaded] = useState(!!snapshot);
  const [libraryFailure, setLibraryFailure] = useState("");
  const [activity, setActivity] = useState<ActivityItem[]>([]);
  const [activityErrors, setActivityErrors] = useState<Record<string, string>>({});
  const [verify, setVerify] = useState<VerifyRecord[]>([]);
  const [pendingRequests, setPending] = useState<number | null>(null);
  const [appStatus, setAppStatus] = useState<AppStatus | null>(null);
  const sync = useRef<LibrarySync | null>(null);

  const reloadLibrary = useCallback(async (hard = false) => {
    try {
      await api.refreshLibrary(hard);
    } catch (e) {
      // Not a skeleton forever: the shelf shows what it has, and why it is not fresh.
      setLibraryFailure(e instanceof Error ? e.message : String(e));
      setLoaded(true);
    }
  }, []);

  const patchLibrary = useCallback((keys: Iterable<string>, patch: Partial<LibraryItem>) => {
    const s = sync.current;
    if (s) return s.patch(keys, patch);
    const ks = new Set(keys);
    setLibrary((l) => l.map((it) => (ks.has(it.key) ? { ...it, ...patch } : it)));
  }, []);

  const reloadActivity = useCallback(() => {
    api
      .activity()
      .then((r) => {
        setActivity(r.items);
        setActivityErrors(r.errors ?? {});
      })
      .catch(() => {});
  }, []);

  const reloadVerify = useCallback(() => {
    api
      .verify()
      .then((r) => setVerify(r.items ?? []))
      .catch(() => {});
  }, []);

  const reloadRequests = useCallback(() => {
    api
      .requests("pending")
      .then((r) => setPending(r.configured ? r.items.length : null))
      .catch(() => setPending(null));
  }, []);

  const reloadStatus = useCallback(() => {
    api
      .status()
      .then(setAppStatus)
      .catch(() => {});
  }, []);

  useEffect(() => {
    const machine = new LibrarySync({
      initial: { etag: snapshot?.etag ?? "", items: snapshot?.items ?? [], errors: snapshot?.errors ?? {} },
      onState: (s) => {
        setLibrary(s.items);
        setLibraryErrors(s.errors);
        (window.requestIdleCallback ?? setTimeout)(() => writeSnapshot(s));
      },
      onSync: () => {
        setLoaded(true);
        setLibraryFailure("");
      },
      onStatus: (status) => {
        if (status === "backoff") {
          setLoaded(true);
          setLibraryFailure("The live library connection is down; retrying.");
        } else if (status === "live") setLibraryFailure("");
      },
    });
    sync.current = machine;
    machine.start();
    reloadStatus();
    reloadActivity();
    reloadVerify();
    reloadRequests();
    const b = setInterval(() => {
      if (document.hidden) return;
      reloadActivity();
      reloadVerify();
    }, 5_000);
    const c = setInterval(() => {
      if (document.hidden) return;
      reloadRequests();
      reloadStatus();
    }, 60_000);
    return () => {
      machine.destroy();
      sync.current = null;
      clearInterval(b);
      clearInterval(c);
    };
  }, [reloadActivity, reloadVerify, reloadRequests, reloadStatus]);

  const errors = libraryFailure ? { ...libraryErrors, library: libraryFailure } : libraryErrors;
  return (
    <Ctx.Provider value={{ user, library, libraryErrors: errors, libraryLoaded, reloadLibrary, patchLibrary, activity, activityErrors, reloadActivity, verify, reloadVerify, pendingRequests, reloadRequests, appStatus, reloadStatus }}>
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
