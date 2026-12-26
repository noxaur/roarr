import { describe, expect, it } from "vitest";
import { planEpisodes, type Option } from "./plan";

const seq = (a: number, b: number) => Array.from({ length: b - a + 1 }, (_, i) => a + i);

// Mirrors internal/release/plan_test.go.
describe("planEpisodes", () => {
  it("prefers a pack on a tie", () => {
    const opts: Option[] = [{ key: "pack", score: 70, rejected: false, covers: seq(1, 10) }];
    for (let e = 1; e <= 10; e++) opts.push({ key: `s${e}`, score: 72, rejected: false, covers: [e] });
    const p = planEpisodes(seq(1, 10), opts);
    expect(p.picks.map((x) => x.key)).toEqual(["pack"]);
  });

  it("prefers clearly better singles", () => {
    const opts: Option[] = [{ key: "pack720", score: 50, rejected: false, covers: seq(1, 10) }];
    for (let e = 1; e <= 10; e++) opts.push({ key: `s${e}`, score: 75, rejected: false, covers: [e] });
    expect(planEpisodes(seq(1, 10), opts).picks).toHaveLength(10);
  });

  it("avoids a pack for a single episode", () => {
    const p = planEpisodes([3], [
      { key: "pack", score: 80, rejected: false, covers: seq(1, 10) },
      { key: "weaker", score: 65, rejected: false, covers: [3] },
      { key: "e3", score: 70, rejected: false, covers: [3] },
      { key: "tie", score: 70, rejected: false, covers: [3] },
    ]);
    expect(p.picks.map((x) => x.key)).toEqual(["e3"]);
  });

  it("fills gaps and reports missing", () => {
    const p = planEpisodes(seq(1, 13), [
      { key: "s1", score: 70, rejected: false, covers: seq(1, 10) },
      { key: "e12", score: 60, rejected: false, covers: [12] },
      { key: "bad", score: 90, rejected: true, covers: seq(11, 20) },
    ]);
    expect(p.picks.map((x) => x.key)).toEqual(["s1", "e12"]);
    expect(p.missing).toEqual([11, 13]);
  });

  it("rescores overlapping packs and breaks equal rates by remaining coverage", () => {
    const p = planEpisodes(seq(1, 5), [
      { key: "first", score: 100, rejected: false, covers: [1] },
      { key: "single", score: 70, rejected: false, covers: [5] },
      { key: "pack", score: 80, rejected: false, covers: [3, 1, 2, 9] },
      { key: "second", score: 73, rejected: false, covers: [4] },
    ]);
    expect(p).toEqual({
      picks: [
        { key: "first", fills: [1], extras: 0 },
        { key: "second", fills: [4], extras: 0 },
        { key: "pack", fills: [3, 2], extras: 1 },
        { key: "single", fills: [5], extras: 0 },
      ],
      missing: [],
    });
  });

  it("keeps input order on ties and skips used keys", () => {
    const p = planEpisodes([10, 3, 1, 1, 2, 4, 5], [
      { key: "same", score: 100, rejected: false, covers: [1] },
      { key: "same", score: 95, rejected: false, covers: [2, 3] },
      { key: "earlier", score: 80, rejected: false, covers: [2] },
      { key: "later", score: 80, rejected: false, covers: [1, 3] },
      { key: "duplicate", score: 20, rejected: false, covers: [4, 4, 8, 8] },
      { key: "rejected", score: 110, rejected: true, covers: [5, 10] },
      { key: "drops to zero", score: 8, rejected: false, covers: [1, 5] },
    ]);
    expect(p).toEqual({
      picks: [
        { key: "same", fills: [1], extras: 0 },
        { key: "earlier", fills: [2], extras: 0 },
        { key: "later", fills: [3], extras: 0 },
        { key: "duplicate", fills: [4, 4], extras: 2 },
      ],
      missing: [5, 10],
    });
  });
});
