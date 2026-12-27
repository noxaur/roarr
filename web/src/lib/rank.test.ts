import { describe, expect, it } from "vitest";
import type { LibraryItem } from "./api";
import { rankLibrary } from "./rank";

const movie = (id: number, title: string, aliases?: string[]): LibraryItem => ({
  id, title, aliases, key: `movie:${id}`, kind: "movie", monitored: true, have: 1, total: 1,
});

describe("rankLibrary", () => {
  it("matches non-Latin titles and aliases without dropping their letters", () => {
    const tokyo = movie(1, "東京", ["Токио"]);
    const items = [movie(2, "京都"), tokyo];
    expect(rankLibrary(items, "東京")).toEqual([tokyo]);
    expect(rankLibrary(items, "ТОКИО")).toEqual([tokyo]);
  });

  it("uses the strongest match within a single title or alias", () => {
    const exact = movie(1, "Blue Moon Rising", ["Beyond Blue Moon", "Blúe—Moon"]);
    const prefix = movie(2, "A Midnight Story", ["Blue Moonlight", "A Blue Moon"]);
    const word = movie(3, "DeepBlue Moon or Blue Moon");
    const substring = movie(4, "AquaBlue Moon");
    const tokens = movie(5, "A Moon in Blue");
    const split = movie(6, "Blue", ["Moon"]);
    const items = [tokens, split, substring, word, prefix, exact];
    expect(rankLibrary(items, " BLUE   moon ", 6)).toEqual([exact, prefix, word, substring, tokens]);
    expect(rankLibrary(items, " — ")).toEqual([]);
  });

  it("keeps the first six from a stable locale sort, including ties at the cutoff", () => {
    const items = ["Zulu", "Álpha", "Beta", "Gamma", "Gamma", "Gamma", "Gamma", "alpha", "Alpha", "Éclair", "Omega"]
      .map((title, id) => movie(id, title, ["L’été & l'hiver"]));
    const sorted = [...items].sort((a, b) => a.title.localeCompare(b.title));
    expect(rankLibrary(items, "lete and lhiver")).toEqual(sorted);
    for (const q of ["l", "été", "and l", "hiver lete", "L'été & l’hiver", "a", "zzz"]) {
      const all = rankLibrary(items, q);
      for (const n of [0, 1, 6, 8, items.length]) expect(rankLibrary(items, q, n)).toEqual(all.slice(0, n));
    }
  });

  it("refreshes renamed titles and aliases when a patch replaces an item with the same key", () => {
    const old = movie(1, "Arrival", ["Story of Your Life"]);
    const keep = movie(2, "Alien");
    const updated = movie(1, "Dune", ["Arrakis"]);
    expect(rankLibrary([old, keep], "story", 6)).toEqual([old]);
    const patched = [keep, updated];
    expect(rankLibrary(patched, "story", 6)).toEqual([]);
    expect(rankLibrary(patched, "arrival", 6)).toEqual([]);
    expect(rankLibrary(patched, "a", 6)).toEqual([keep, updated]);
    expect(rankLibrary(patched, "dune", 6)[0]).toBe(updated);
  });
});
