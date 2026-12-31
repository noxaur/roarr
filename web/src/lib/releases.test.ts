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

  it("retains both earlier warnings when only the last manual pick is new", async () => {
    const all = [pick("one", 1), pick("two", 2), pick("three", 3)];
    const previous = new Map([
      ["one", { ok: true, unconfirmed: true, message: "Check Sonarr.", fills: [1] }],
      ["two", { ok: true, unconfirmed: true, message: "Check native.json.", fills: [2] }],
    ]);
    const out = await grabWithRetries(all, all, [1, 2, 3], "tv", {}, async (r) => {
      expect(r.key).toBe("three");
      return success;
    }, previous);
    expect(out).toMatchObject({ sent: 1, error: previous.get("one"), warnings: "Check Sonarr. Check native.json." });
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

describe("episode assignments across Get attempts", () => {
  const pick = (key: string, score: number, ...covers: number[]) => ({ ...rel(covers), key, score });
  const ok = { ok: true, message: "queued" };
  const refused = { ok: false, retryable: true, message: "expired" };
  const a = pick("A", 100, 1);
  const b = pick("B", 96, 2);
  const pack = pick("P", 80, 1, 2);
  const c = pick("C", 42, 2);

  it.each([
    { all: [a, pick("B", 90, 2, 3), pick("C", 75, 2), pick("Q", 60, 2, 3), pick("D", 40, 3)], wanted: [1, 2, 3],
      calls: [["A", [1]], ["B", [2, 3]], ["C", [2]], ["D", [3]]] },
    { all: [pick("P", 100, 1, 2), pick("B", 60, 3), pick("Q", 80, 2, 3), pick("C", 40, 3)], wanted: [1, 3],
      calls: [["P", [1]], ["B", [3]], ["C", [3]]] },
    { all: [pick("B", 100, 1), pack, pick("D", 55, 1)], wanted: [1, 2],
      calls: [["B", [1]], ["P", [2]], ["D", [1]]] },
  ])("keeps fallback assignments disjoint for $wanted", async ({ all, wanted, calls }) => {
    const sent: unknown[] = [];
    const out = await grabWithRetries(planFor(all, wanted, "tv").picks, all, wanted, "tv", {}, async (r, opts) => {
      sent.push([r.key, opts.fills]);
      return r.key === "B" ? refused : ok;
    });
    expect(out.error).toBeUndefined();
    expect(sent).toEqual(calls);
  });

  it.each([ok, { ...ok, unconfirmed: true }, { ok: false, message: "lost" }])(
    "keeps earlier submissions out of automatic alternatives for one remaining sheet row (%o)", async (first) => {
      const all = [a, b, pack, c];
      const plan = planFor(all, [1, 2], "tv");
      const history = new Map([["A", { ...first, fills: [1] }], ["B", { ...refused, fills: [2] }]]);
      const { picksToGrab } = sheetSelection(plan, all, new Set(["A", "B"]), history);
      expect(picksToGrab).toEqual([{ release: b, fills: [2] }]);
      const calls: unknown[] = [];
      await grabWithRetries(picksToGrab, all, [1, 2], "tv", {}, async (r, opts) => {
        calls.push([r.key, opts.fills]);
        return r === b ? refused : ok;
      }, history);
      expect(calls).toEqual([["B", [2]], ["C", [2]]]);
    },
  );

  it("keeps a successful substitute across card and sheet presses without marking the refusal successful", async () => {
    const all = [a, b, pack, c];
    const plan = planFor(all, [1, 2], "tv");
    const history = new Map<string, typeof ok & { fills: number[] }>();
    const calls: string[] = [];
    const press = () => grabWithRetries(plan.picks, all, [1, 2], "tv", {}, async (r, opts) => {
      calls.push(r.key);
      const result = r === b && calls.length === 2 ? refused : ok;
      history.set(r.key, { ...result, fills: opts.fills });
      return result;
    }, new Map(history));
    expect((await press()).sent).toBe(2);
    expect((await press()).sent).toBe(0);
    expect(calls).toEqual(["A", "B", "C"]);
    expect(sheetSelection(plan, all, new Set(["A", "B"]), history).selected).toEqual([]);
    expect(history.get("B")?.ok).toBe(false);
  });

  it("trims confirmed and queued IDs, allows changed assignments and explicit alternatives", async () => {
    const all = [a, b, pack, c];
    const prior = new Map([["P", { ...ok, fills: [1], covers: [1, 2] }]]);
    const calls: unknown[] = [];
    const submit = async (r: Release, opts: { fills: number[] }) => {
      calls.push([r.key, opts.fills]);
      return ok;
    };
    await grabWithRetries([{ release: a, fills: [1] }], all, [1], "tv", {}, submit, prior);
    await grabWithRetries([{ release: pack, fills: [1, 2] }], all, [1, 2], "tv", {}, submit, prior);
    await grabWithRetries([{ release: pack, fills: [1, 2] }], all, [1, 2], "tv", {}, submit, undefined, new Set([2]));
    await grabWithRetries([a], all, [1], "tv", { force: true }, submit, prior);
    expect(calls).toEqual([["P", [2]], ["P", [1]], ["A", [1]]]);
  });

  it("protects uncertain coverage even after a release disappears from the results", async () => {
    const previous = new Map([["P", { ...ok, unconfirmed: true, fills: [1], covers: [1, 2] }]]);
    const out = await grabWithRetries([{ release: b, fills: [2] }], [b, c], [2], "tv", {}, async () => {
      throw new Error("must not resubmit");
    }, previous);
    expect(out.error?.unconfirmed).toBe(true);
  });

  it("allows the planned pack after a definite episode-level refusal", async () => {
    const all = [a, pack, c];
    const calls: string[] = [];
    await grabWithRetries(planFor(all, [1, 2], "tv").picks, all, [1, 2], "tv", {}, async (r) => {
      calls.push(r.key);
      return r === a ? { ok: false, message: "declined", rejections: ["Episode is not wanted"] } : ok;
    });
    expect(calls).toEqual(["A", "P"]);
  });

  it("reports an uncertain second manual choice even if the first one succeeded", async () => {
    const out = await grabWithRetries([b, c], [b, c], [2], "tv", {}, async (r) => r === b ? ok : { ...ok, unconfirmed: true });
    expect(out.sent).toBe(1);
    expect(out.error?.unconfirmed).toBe(true);
  });
});

it("retains pack assignments when a different sheet row is changed", async () => {
  const [a, pack, three, other] = [[1], [1, 2], [3], [3]].map((ids, i) => ({ ...rel(ids), key: String(i), score: [100, 75, 65, 60][i] }));
  const all = [a, pack, three, other];
  const plan = planFor(all, [1, 2, 3], "tv");
  const history = new Map([[a.key, { ok: true, message: "queued", fills: [1] }]]);
  const { picksToGrab } = sheetSelection(plan, all, new Set([a.key, pack.key, other.key]), history);
  const calls: unknown[] = [];
  await grabWithRetries(picksToGrab, all, [1, 2, 3], "tv", {}, async (r, opts) => {
    calls.push([r.key, opts.fills]);
    return { ok: true, message: "queued" };
  }, history);
  expect(calls).toEqual([[pack.key, [2]], [other.key, [3]]]);
  const onlyPack = sheetSelection(plan, all, new Set([pack.key]), new Map());
  expect(onlyPack.picksToGrab).toEqual([{ release: pack, fills: [2, 1] }]);
});

it("does not count skipping an overlapping pack as the last attempt for its target", async () => {
  const all = [[2, 3], [2, 3], [2, 3], [2], [2, 3], [3]].map((ids, i) =>
    ({ ...rel(ids), key: String(i), score: [100, 99, 98, 75, 60, 40][i] }));
  const calls: string[] = [];
  const out = await grabWithRetries(planFor(all, [2, 3], "tv").picks, all, [2, 3], "tv", {}, async (r) => {
    calls.push(r.key);
    return { ok: calls.length > 3, retryable: calls.length <= 3, message: r.key };
  });
  expect(calls).toEqual(["0", "1", "2", "3", "5"]);
  expect(out.error).toBeUndefined();
});
