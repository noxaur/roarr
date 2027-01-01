import { describe, expect, it, vi } from "vitest";
import { createActivityFeed, downloadMessages, isActive, needsYou, retryRequest, reuseActivity, statusText } from "./activity";
import type { ActivityItem } from "./api";

const item = (status: string) => ({ status }) as ActivityItem;
// Every status internal/app sends (ActivityItem.Status).
const STATUSES = ["downloading", "queued", "paused", "importing", "warning", "failed", "stalled", "replacing"];

it("publishes rows and upstream errors together and stops notifying unmounted views", () => {
  const feed = createActivityFeed();
  const updated = vi.fn(feed.snapshot);
  const unsubscribe = feed.subscribe(updated);
  const activity = [item("queued")];
  const activityErrors = { sonarr: "Offline" };
  feed.update(activity, activityErrors);
  expect(updated).toHaveReturnedWith({ activity, activityErrors });
  unsubscribe();
  feed.update([], {});
  expect(updated).toHaveBeenCalledOnce();
  expect(feed.snapshot()).toEqual({ activity: [], activityErrors: {} });
});

it("keeps active titles stable across queue changes and recomputes each title's furthest progress", () => {
  const feed = createActivityFeed();
  const first = { ...item("downloading"), id: "a", href: "/tv/1", progress: 0.7 };
  const second = { ...first, id: "b", progress: 0.2 };
  const movie = { ...first, id: "c", href: "/movie/4", status: "queued", progress: 0 };
  feed.update([first, second, movie], {});
  const active = feed.activeHrefs();
  expect(active).toEqual(new Set([first.href, movie.href]));
  expect(feed.progress(first.href)).toBe(0.7);
  expect(feed.progress(movie.href)).toBe(0);

  feed.update([movie, { ...second, progress: 0.3 }, { ...first, status: "failed" }], {});
  expect(feed.activeHrefs()).toBe(active);
  expect(feed.progress(first.href)).toBe(0.3);
  feed.update([movie, { ...second, href: "/tv/2" }], {});
  expect(feed.activeHrefs()).toEqual(new Set(["/tv/2", movie.href]));
  expect(feed.progress(first.href)).toBeUndefined();
  expect(active.has(first.href)).toBe(true);
});

it("keeps unchanged downloads by identity in the new queue order", () => {
  const queued = { ...item("queued"), id: "a", episodeIds: [1, 2] };
  const active = { ...item("downloading"), id: "b", speed: 10 };
  const added = { ...item("queued"), id: "c" };
  const faster = { ...active, speed: 20 };
  const feed = createActivityFeed();
  feed.update([queued, active, { ...queued, id: "gone" }], {});
  feed.update([faster, added, structuredClone(queued)], {});
  const next = feed.snapshot().activity;
  expect(next).toEqual([faster, added, queued]);
  expect(next[2]).toBe(queued);
});

it("refreshes the row when only a message, file or retry target changes", () => {
  const pack = {
    id: "tv", status: "downloading", progress: 0.5, episodeIds: [1], messages: ["Waiting"],
    watch: { files: [{ index: 0, progress: 0.5 }] },
  } as ActivityItem;
  const [same] = reuseActivity([pack], [structuredClone(pack)]);
  expect(same).toBe(pack);
  for (const change of [
    { status: "paused" }, { progress: 0.6 }, { messages: ["Retrying"] }, { episodeIds: [2] },
    { watch: { files: [{ index: 0, progress: 1, imported: true }] } },
    { watch: { files: [{ index: 0, progress: 0.5, error: "Disk full" }] } },
  ]) {
    const updated = { ...pack, ...change } as ActivityItem;
    expect(reuseActivity([pack], [updated])[0]).toBe(updated);
  }
});

describe("download statuses", () => {
  it("distinguishes activity from downloads that need a decision", () => {
    expect(STATUSES.filter((s) => isActive(item(s)))).toEqual(["downloading", "queued", "paused", "importing", "replacing"]);
    expect(STATUSES.filter((s) => needsYou(item(s)))).toEqual(["warning", "failed", "stalled"]);
  });

  it("asks for help when a stalled download has no automatic retry", () => {
    expect(needsYou(item("stalled"))).toBe(true);
    expect(statusText("stalled")).toBe("Stalled");
  });

  it("keeps a paused download in the list without asking for the user", () => {
    expect(isActive(item("paused"))).toBe(true);
    expect(needsYou(item("paused"))).toBe(false);
    expect(statusText("paused")).toBe("Paused");
  });

  it("labels every status but a plain download", () => {
    for (const s of STATUSES) expect([s, statusText(s) !== ""]).toEqual([s, s !== "downloading"]);
  });
});

it("explains a native stall without asking for action while roarr can recover", () => {
  const stalled = { ...item("stalled"), source: "roarr" };
  expect(isActive(stalled)).toBe(true);
  expect(needsYou(stalled)).toBe(false);
  expect(downloadMessages(stalled).join(" ")).toContain("After an hour without progress");
  expect(needsYou(item("replacing"))).toBe(false);
});

it("names the service when it sent no reason and preserves distinct reasons once", () => {
  const warning = { ...item("warning"), source: "sonarr", messages: [" "] };
  expect(downloadMessages(warning).join(" ")).toContain("Check Sonarr");
  expect(downloadMessages({ ...warning, messages: ["Disk full", "Disk full", "Import blocked"] })).toEqual(["Disk full", "Import blocked"]);
});

it("retries native previews by hash and never falls back to an unscoped grab", () => {
  for (const href of ["/movie/tmdb/42", "/tv/tvdb/5?tmdb=42"]) {
    const row = { ...item("failed"), kind: href.split("/")[1], source: "roarr", href };
    expect(retryRequest(row, [])).toBeUndefined();
    expect(retryRequest({ ...row, downloadId: "abc" }, [])?.replaceNative).toEqual({ hash: "abc", href });
  }
  const show = { ...item("failed"), kind: "tv", source: "sonarr", href: "/tv/7" };
  expect(retryRequest(show, [])).toBeUndefined();
  expect(retryRequest({ ...show, episodeIds: [32] }, [])).toEqual({ kind: "tv", seriesId: 7, episodeIds: [32] });
});
