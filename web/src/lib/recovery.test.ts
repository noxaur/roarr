import { describe, expect, it, vi } from "vitest";
import type { Release } from "./api";
import { grabFailure } from "./actions";
import { searchAdvice } from "./recovery";
import type { LivePlan } from "./releases";
import type { IndexerState } from "./useSearch";

const done = { done: true, errored: false, indexers: new Map<number, IndexerState>() };
const empty: LivePlan = { picks: [], missing: [1], all: [], size: 0 };
const rejected = (...reasons: string[]) => ({ rejected: true, reasons }) as Release;

describe("Get recovery", () => {
  it("keeps quiet until the search ends and when nothing is missing", () => {
    expect(searchAdvice({ ...done, done: false }, empty)).toBeUndefined();
    expect(searchAdvice(done, { ...empty, missing: [] })).toBeUndefined();
    expect(searchAdvice(done, empty)?.action).toBe("empty");
  });

  it("counts affected indexers once and keeps a partial plan available", () => {
    const indexers = new Map([[3, { errors: ["timeout", "timeout"] } as IndexerState]]);
    expect(searchAdvice({ ...done, indexers }, empty)).toEqual({ action: "retry", message: "1 indexer reported an error." });
    expect(searchAdvice({ ...done, indexers }, { ...empty, all: [rejected("different title")] })?.action).toBe("retry");
    const plan = { ...empty, picks: [{ release: {} as Release, fills: [2] }] };
    expect(searchAdvice({ ...done, indexers }, plan)?.action).toBe("partial");
    expect(searchAdvice({ ...done, done: false, errored: true }, plan)?.action).toBe("retry");
  });

  it("only attributes a cause shared by all rejected releases", () => {
    const all = [rejected("0 seeders", "French audio"), rejected("French audio")];
    expect(searchAdvice(done, { ...empty, all })).toEqual({ action: "review", message: "2 releases rejected · French audio" });
    all.push(rejected("remux"));
    expect(searchAdvice(done, { ...empty, all })?.message).toBe("3 releases rejected");
  });

  it("offers another pick only after a definite release failure", () => {
    const review = vi.fn();
    grabFailure({ ok: false, retryable: true, message: "expired" }, review).action.onClick();
    expect(review).toHaveBeenCalledOnce();
    expect(grabFailure({ ok: false, message: "response lost" }, review).action.label).toBe("Downloads");
    expect(grabFailure({ ok: false, message: "declined", rejections: ["Episode is not wanted"] }, review).action.label).toBe("Review");
  });
});
