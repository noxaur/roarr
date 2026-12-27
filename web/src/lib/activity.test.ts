import { describe, expect, it } from "vitest";
import { downloadMessages, isActive, needsYou, retryRequest, statusText } from "./activity";
import type { ActivityItem } from "./api";

const item = (status: string) => ({ status }) as ActivityItem;
// Every status internal/app sends (ActivityItem.Status).
const STATUSES = ["downloading", "queued", "paused", "importing", "warning", "failed", "stalled", "replacing"];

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
