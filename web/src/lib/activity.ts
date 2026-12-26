import type { ActivityItem, VerifyRecord } from "./api";
import { byHash, forActivity, isBlocking, orphans } from "./verify";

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

export function downloadGroups(activity: ActivityItem[], verify: VerifyRecord[]) {
  const checks = byHash(verify);
  const recOf = (a: ActivityItem) => a.status === "replacing" ? undefined : forActivity(checks, a);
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
