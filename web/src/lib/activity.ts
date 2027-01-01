import type { AutoBody } from "./actions";
import type { ActivityItem, LibraryItem, VerifyRecord } from "./api";
import { byHash, forActivity, isBlocking, isFlagged, orphans } from "./verify";

// Publishing every speed change through the store context makes React walk
// even memoized rows to find consumers. Only activity views need these ticks.
export function createActivityFeed() {
  const listeners = new Set<() => void>();
  let current: { activity: ActivityItem[]; activityErrors: Record<string, string> } = { activity: [], activityErrors: {} };
  let activeHrefs: ReadonlySet<string> = new Set();
  let progress = new Map<string, number>();
  return {
    snapshot: () => current,
    activeHrefs: () => activeHrefs,
    progress: (href: string) => progress.get(href),
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    update(items: ActivityItem[], errors: Record<string, string>) {
      current = { activity: reuseActivity(current.activity, items), activityErrors: errors };
      // The shelf needs a new snapshot only when titles enter or leave. Its bars read progress separately.
      progress = new Map();
      for (const a of items) {
        if (a.href && isActive(a)) progress.set(a.href, Math.max(progress.get(a.href) ?? 0, a.progress));
      }
      if (progress.size !== activeHrefs.size || [...progress.keys()].some((href) => !activeHrefs.has(href))) {
        activeHrefs = new Set(progress.keys());
      }
      for (const listener of listeners) listener();
    },
  };
}

// Activity arrives as full JSON snapshots. Keep unchanged rows by identity,
// including when a download moves or its neighbours leave the queue.
export function reuseActivity(previous: ActivityItem[], incoming: ActivityItem[]) {
  if (!previous.length) return incoming;
  const byId = new Map(previous.map((a) => [a.id, a]));
  return incoming.map((a) => {
    const old = byId.get(a.id);
    return old && JSON.stringify(old) === JSON.stringify(a) ? old : a;
  });
}

const autoRetry = (a: ActivityItem) => a.status === "stalled" && a.source === "roarr";

export const isActive = (a: ActivityItem) =>
  ["downloading", "queued", "importing", "paused", "replacing"].includes(a.status) || autoRetry(a);

export const needsYou = (a: ActivityItem) =>
  a.status === "warning" || a.status === "failed" || (a.status === "stalled" && !autoRetry(a));

export const statusText = (s: string) =>
  ({ warning: "Warning", failed: "Failed", stalled: "Stalled", importing: "Importing", queued: "Queued", paused: "Paused", replacing: "Finding a replacement" })[s] ?? "";

export function downloadMessages(a: ActivityItem) {
  const messages = new Set([...(a.messages ?? []), a.watch?.message].map((m) => m?.trim()).filter((m): m is string => !!m));
  for (const file of a.watch?.files ?? []) {
    if (file.error) messages.add(`${file.name}: ${file.error}`);
  }
  if (autoRetry(a)) {
    messages.add("No data is arriving. After an hour without progress, roarr will look for another release.");
  } else if (needsYou(a) && !messages.size) {
    const source = a.source === "sonarr" ? "Sonarr" : a.source === "radarr" ? "Radarr" : "the download client";
    messages.add(a.status === "stalled" ? "No data is arriving. Wait for peers or try another release." : `Check ${source} for details. No reason was reported.`);
  }
  return [...messages];
}

export function retryRequest({ kind, href, source, downloadId, episodeIds }: ActivityItem, library: LibraryItem[]): AutoBody | undefined {
  if (!href || (kind !== "movie" && kind !== "tv")) return;
  if (source === "roarr") return downloadId ? { kind, replaceNative: { hash: downloadId, href } } : undefined;
  const target = href.match(/^\/(tv|movie)\/([1-9]\d*)$/);
  if (!target || target[1] !== kind) return;
  const id = Number(target[2]);
  if (kind === "tv") return episodeIds?.length ? { kind, seriesId: id, episodeIds } : undefined;
  const tmdbId = library.find((x) => x.kind === kind && x.id === id)?.tmdbId;
  if (tmdbId) return { kind, movies: [tmdbId] };
}

// Even an unchanged badge gets a fresh record. Compare the full check so an open
// popover picks up new reasons and actions when the verdict level stays the same.
export function sameCheck(a?: VerifyRecord, b?: VerifyRecord) {
  return a === b || (!!a && !!b && JSON.stringify(a) === JSON.stringify(b));
}

export function downloadGroups(activity: ActivityItem[], verify: VerifyRecord[]) {
  const checks = byHash(verify);
  // Pending and passed checks usually have nothing to display or compare.
  const recOf = (a: ActivityItem) => {
    if (a.status === "replacing") return;
    const r = forActivity(checks, a);
    return r && isFlagged(r) ? r : undefined;
  };
  const attention: ActivityItem[] = [];
  const rest: ActivityItem[] = [];
  for (const a of activity) {
    const r = recOf(a);
    if (needsYou(a) || (r && isBlocking(r))) attention.push(a);
    else rest.push(a);
  }
  const done = orphans(verify, activity);
  return { attention, rest, done, recOf, needs: attention.length + done.length };
}
