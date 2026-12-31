import { describe, expect, it } from "vitest";
import type { Release } from "./api";
import { grabWithRetries, planFor } from "./releases";
import { finalReleases, mergeRelease, settleStreams, streamProgress } from "./useSearch";

describe.each([false, true])("independent search streams, reversed=%s", (reverse) => {
  const a = {
    key: "hash:a:1", guid: "a", infoHash: "a", indexer: "A", indexerId: 1, indexers: ["A"], downloadUrl: "https://a/post",
    seeders: 2, score: 60, mergeRank: 2, rejected: false, covers: [1],
  } as Release;
  const b = { ...a, guid: "b", indexer: "B", indexerId: 2, indexers: ["B"], downloadUrl: "https://b/post" };

  function streamed(first: Release, second: Release) {
    const rows = new Map<string, Release>();
    for (const row of reverse ? [second, first] : [first, second]) mergeRelease(rows, row);
    return [...finalReleases(rows).values()];
  }

  it("keeps all indexers and the usable link, even against a higher seed count", () => {
    const broken = { ...b, rejected: true, mergeRank: 0, seeders: 80, score: 73, downloadUrl: undefined };
    const rows = streamed(a, broken);
    expect(rows).toHaveLength(1);
    expect(rows[0]).toMatchObject({ ...a, indexers: expect.arrayContaining(["A", "B"]) });
    expect(streamed(a, b)[0].indexer).toBe("A");
    expect(streamed(a, { ...b, seeders: 80 })[0].indexer).toBe("B");
  });

  it("keeps an eligible cross-post link for retry", () => {
    expect(streamed(a, b)[0]).toMatchObject({ downloadUrl: a.downloadUrl, alternateLinks: [b.downloadUrl] });
    const blocked = { ...b, rejected: true, mergeRank: 0 };
    expect(streamed(a, blocked)[0]).not.toHaveProperty("alternateLinks");
  });

  it("refreshes the link on a new observation of the same post", () => {
    const refreshed = { ...a, downloadUrl: "https://a/fresh" };
    expect(streamed(a, refreshed)[0].downloadUrl).toBe(reverse ? a.downloadUrl : refreshed.downloadUrl);
  });

  it("respects an explicit audio rejection for the same torrent", () => {
    const rows = streamed(a, { ...b, mergeRank: 3, rejected: true, reasons: ["French audio"] });
    expect(planFor(rows, [1], "tv").missing).toEqual([1]);
  });

  it.each(["show:1024", "hash:a"])("keeps distinct coverage for %s", (prefix) => {
    const infoHash = prefix === "hash:a" ? "a" : undefined;
    const list = { ...a, key: prefix + ":1:3", infoHash, covers: [1, 3] };
    const range = { ...b, key: prefix + ":1:2:3", infoHash, covers: [1, 2, 3] };
    const rows = streamed(list, range);
    expect(rows).toHaveLength(2);
    expect(planFor(rows, [1, 2, 3], "tv").picks).toEqual([{ release: range, fills: [1, 2, 3] }]);
  });

  it("retries a distinct hash in server order after a confirmed failure", async () => {
    const rows = streamed(a, { ...b, key: "hash:b:1", infoHash: "b" });
    const attempts: string[] = [];
    const { sent } = await grabWithRetries(planFor(rows, [1], "tv").picks, rows, [1], "tv", {}, async (r) => {
      attempts.push(r.indexer);
      return { ok: r.indexer === "B", retryable: r.indexer === "A", message: "" };
    });
    expect(attempts).toEqual(["A", "B"]);
    expect(sent).toBe(1);
  });
});

describe("settleStreams", () => {
  it("is not done while a stream is open", () => {
    expect(settleStreams([])).toEqual({ done: false, errored: false });
    expect(settleStreams(["done", undefined])).toEqual({ done: false, errored: false });
    expect(settleStreams(["error", undefined])).toEqual({ done: false, errored: true });
  });

  it("is done when every stream finished cleanly", () => {
    expect(settleStreams(["done", "done"])).toEqual({ done: true, errored: false });
  });

  it("is errored, not done, when one of several streams ended in an error", () => {
    expect(settleStreams(["done", "error"])).toEqual({ done: false, errored: true });
  });
});

it("drops cancelled queries and failures without changing the surviving stream", () => {
  const indexer = { name: "A", queries: 1, answered: 1, errors: [] };
  const kept = { indexers: new Map([[9, indexer]]) };
  const dropped = { error: "connection lost", indexers: new Map([[9, { ...indexer, queries: 2, errors: ["timeout"] }]]) };
  const both = streamProgress([kept, dropped]);
  expect(both.error).toBe("connection lost");
  expect(both.indexers.get(9)).toMatchObject({ queries: 3, answered: 2, errors: ["timeout"] });
  const one = streamProgress([kept]);
  expect(one.error).toBeUndefined();
  expect(one.indexers.get(9)).toMatchObject({ queries: 1, answered: 1, errors: [] });
  expect(streamProgress([]).indexers.size).toBe(0);
});
