import { describe, expect, it } from "vitest";
import type { Release } from "./api";
import { fitScore, grabWithRetries, isPack, planFor, sheetSelection } from "./releases";

const rel = (covers: number[]) => ({ score: 100, covers }) as Release;

describe("fitScore", () => {
  it("charges one grab for a release that fills exactly what is wanted", () => {
    expect(fitScore(rel([1]), new Set([1]), "tv")).toBe(92);
  });
  it("charges the planner's waste factor for each episode nobody asked for", () => {
    expect(fitScore(rel([1, 2, 3]), new Set([1]), "tv")).toBeCloseTo(22);
  });
  it("rejects a release that fills nothing", () => {
    expect(fitScore(rel([2]), new Set([1]), "tv")).toBe(-1);
  });
});

describe("grabWithRetries", () => {
  const pick = (key: string, ...covers: number[]) => ({ ...rel(covers), key });
  const failed = { ok: false, retryable: true, message: "expired" };
  const success = { ok: true, message: "queued" };

  it("keeps an uncertain second manual submission for an already filled episode visible", async () => {
    const all = [pick("one", 1), pick("another", 1)];
    const unknown = { ok: true, unconfirmed: true, message: "Check Sonarr Activity." };
    const out = await grabWithRetries(all, all, [1], "tv", {}, async (r) => r === all[0] ? success : unknown);
    expect(out).toMatchObject({ sent: 1, error: unknown, warnings: unknown.message });
  });

  it("keeps distinct warnings across manual grabs without counting unsaved jobs", async () => {
    const all = [pick("one", 1), pick("two", 2), pick("three", 3)];
    const warning = "Restarting now could lose this job.";
    const unsaved = { ok: true, unconfirmed: true, message: warning, warning };
    const out = await grabWithRetries(all, all, [1, 2, 3], "tv", {}, async (r) =>
      r === all[2] ? { ...success, warning: "Check monitoring." } : unsaved,
    );
    expect(out).toMatchObject({ sent: 1, error: unsaved, warnings: warning + " Check monitoring." });
  });

  it("submits the planned fills even when a pack also covers a better single", async () => {
    const all = [{ ...pick("pack", 1, 2), score: 72 }, pick("one", 1)];
    const { picks } = planFor(all, [1, 2], "tv");
    const calls: unknown[] = [];
    await grabWithRetries(picks, all, [1, 2], "tv", {}, async (r, opts) => {
      calls.push([r.key, opts.fills]);
      return success;
    });
    expect(calls).toEqual([["one", [1]], ["pack", [2]]]);
  });

  it("replans a pack that would download an uncertain single as an extra", async () => {
    const all = [pick("one", 1), { ...pick("pack", 1, 2), score: 72 }, { ...pick("two", 2), score: 50 }];
    const { picks } = planFor(all, [1, 2], "tv");
    expect(picks.map((p) => p.release.key)).toEqual(["one", "pack"]);
    const calls: string[] = [];
    const out = await grabWithRetries(picks, all, [1, 2], "tv", {}, async (r) => {
      calls.push(r.key);
      return r.key === "one" ? { ...success, unconfirmed: true } : success;
    });
    expect(calls).toEqual(["one", "two"]);
    expect(out.sent).toBe(1);
    expect(out.error?.unconfirmed).toBe(true);
  });

  it("counts only new sends and checks whether an earlier grab covered these episodes", async () => {
    const all = [pick("pack", 1, 2), pick("three", 3)];
    const previous = new Map([["pack", { ...success, fills: [1] }]]);
    const calls: unknown[] = [];
    const send = (wanted: number[]) => grabWithRetries(planFor(all, wanted, "tv").picks, all, wanted, "tv", {}, async (r, opts) => {
      calls.push([r.key, opts.fills]);
      return success;
    }, previous);
    expect((await send([1, 3])).sent).toBe(1);
    expect(calls).toEqual([["three", [3]]]);
    calls.length = 0;
    expect((await send([2, 3])).sent).toBe(2);
    expect(calls).toEqual([["three", [3]], ["pack", [2]]]);
  });

  it("splits a failed manual pack and keeps watch-first without forcing alternatives", async () => {
    const pack = pick("pack", 1, 2, 3);
    const all = [pack, pick("one", 1), pick("two", 2), pick("three", 3)];
    const calls: unknown[] = [];
    const out = await grabWithRetries([pack], all, [1, 2], "tv", { force: true, watchFirst: true }, async (r, opts) => {
      calls.push([r.key, opts.fills, opts.watchFirst, opts.force]);
      return r === pack ? failed : success;
    });
    expect(calls).toEqual([["pack", [1, 2], true, true], ["one", [1], true, false], ["two", [2], true, false]]);
    expect(out.error).toBeUndefined();
    expect(out.sent).toBe(2);
  });

  it("requires a positive score for automatic movie picks and retries, but allows manual choices", async () => {
    const all = [-4.6, 0, 1].map((score) => ({ ...pick(String(score)), movieTmdb: 1, score }));
    const { picks } = planFor(all, [1], "movie");
    expect(picks.map((p) => p.release.score)).toEqual([1]);
    expect(planFor(all.slice(0, 2), [1], "movie").missing).toEqual([1]);
    const calls: number[] = [];
    const out = await grabWithRetries(picks, all, [1], "movie", {}, async (r) => {
      calls.push(r.score);
      return failed;
    });
    expect(out.error).toEqual(failed);
    expect(calls).toEqual([1]);
    const manual = await grabWithRetries([all[0]], all, [1], "movie", {}, async (r) => {
      calls.push(r.score);
      return success;
    });
    expect(calls).toEqual([1, -4.6]);
    expect(manual.sent).toBe(1);
  });

  it("tries only alternatives for the failed movie and skips rejected releases", async () => {
    const all = [1, 2, 2, 2].map((movieTmdb, i) => ({ ...pick(String(i)), movieTmdb, rejected: i === 2 }));
    const calls: string[] = [];
    const out = await grabWithRetries(all.slice(0, 2), all, [1, 2], "movie", {}, async (r) => {
      calls.push(r.key);
      return r.key === "1" ? failed : success;
    });
    expect(calls).toEqual(["0", "1", "3"]);
    expect(out.error).toBeUndefined();
  });

  it("keeps a partial failure visible and stops on an uncertain submission", async () => {
    const all = [pick("a", 1), pick("b", 2), pick("c", 1)];
    const out = await grabWithRetries(all.slice(0, 2), all, [1, 2], "tv", {}, async (r) =>
      r.key === "a" ? { ok: false, message: "unknown" } : success,
    );
    expect(out.error?.message).toBe("unknown");
    expect(out.sent).toBe(1);
  });

  it("stops after four attempts even when more releases match", async () => {
    const all = ["a", "b", "c", "d", "e"].map((k) => pick(k, 1));
    const calls: string[] = [];
    const out = await grabWithRetries([all[0]], all, [1], "tv", {}, async (r) => {
      calls.push(r.key);
      return failed;
    });
    expect(calls).toEqual(["a", "b", "c", "d"]);
    expect(out.error).toEqual(failed);
  });
});

it("does not retry an expired manual pick after losing the response for another pick of that movie", async () => {
  const all = ["expired", "unknown", "other"].map((key) => ({ ...rel([]), key, movieTmdb: 1 }));
  const calls: string[] = [];
  const out = await grabWithRetries(all.slice(0, 2), all, [1], "movie", {}, async (r) => {
    calls.push(r.key);
    return { ok: false, retryable: r.key === "expired", message: r.key };
  });
  expect(calls).toEqual(["expired", "unknown"]);
  expect(out.error?.message).toBe("unknown");
});

it("avoids a fallback pack overlapping a lost submission", async () => {
  const all = [[1], [2], [1, 2], [2]].map((ids, i) => ({ ...rel(ids), key: String(i), score: i === 3 ? 40 : 100 }));
  const calls: string[] = [];
  await grabWithRetries(all.slice(0, 2), all, [1, 2], "tv", {}, async (r) => {
    calls.push(r.key);
    return { ok: false, retryable: r.key === "1", message: r.key };
  });
  expect(calls).toEqual(["0", "1", "3"]);
});

it("keeps an approved but unconfirmed push out of retries and the confirmed count", async () => {
  const all = ["approved", "fallback"].map((key) => ({ ...rel([1]), key }));
  const calls: string[] = [];
  const out = await grabWithRetries([all[0]], all, [1], "tv", {}, async (r) => {
    calls.push(r.key);
    return { ok: true, unconfirmed: true, message: "history unavailable" };
  });
  expect(calls).toEqual(["approved"]);
  expect(out.sent).toBe(0);
  expect(out.error?.unconfirmed).toBe(true);
});

it("filters packs by release kind even when only part of a season is mapped", () => {
  for (const kind of ["season", "multi-season", "complete", "multi"]) {
    expect(isPack({ ...rel([1]), kind })).toBe(true);
  }
  expect(isPack({ ...rel([1, 2]), kind: "episode" })).toBe(false);
  expect(isPack({ ...rel([1, 2]), kind: "unknown" })).toBe(true);
  expect(isPack({ ...rel([]), kind: "unknown" })).toBe(false);
});

it("holds filtered picks for review without losing the plan or a manual choice", () => {
  const hd = { ...rel([]), key: "movie,hd", movieTmdb: 1 };
  const uhd = { ...hd, key: "uhd", score: 80 };
  const plan = planFor([hd, uhd], [1], "movie");
  const automatic = new Map(plan.picks.map((p) => [p.release.key, p.fills]));
  const results = new Map();
  expect(sheetSelection(plan, [uhd], automatic, results)).toMatchObject({ hidden: 1, picksToGrab: [] });
  expect(sheetSelection(plan, plan.all, automatic, results).picksToGrab).toEqual([{ release: hd, fills: [1] }]);
  expect(sheetSelection(plan, [uhd], new Set([uhd.key]), results).picksToGrab).toEqual([uhd]);
  expect(sheetSelection(plan, [uhd], new Set(), results).picksToGrab).toEqual([]);
  results.set(hd.key, { ok: true, message: "sent" });
  expect(sheetSelection(plan, [uhd], automatic, results)).toMatchObject({ hidden: 0, picksToGrab: [] });
});
