import { expect, it } from "vitest";
import type { EpisodeDetail } from "@/lib/api";
import { searchStreams } from "@/lib/useSearch";
import { episodeFiles, seriesStreams } from "./Series";

const first: EpisodeDetail = { id: 10001, season: 1, number: 1, title: "One", aired: true, hasFile: true, monitored: true };
const second = { ...first, id: 10002, number: 2 };

it("waits for an explicit search when Search early is off, regardless of the initial gaps", () => {
  const show = { inLibrary: true, id: 42 };
  const off = { prefetch: false, requested: false };
  for (const ids of [[1], [1, 2, 3], [1, 2, 3, 4]]) {
    expect(seriesStreams(show, ids, [1], off)).toEqual([]);
  }
  const manual = { prefetch: false, requested: true };
  expect(seriesStreams(show, [1, 2], [1, 2], manual)).toEqual([
    { kind: "tv", id: "42", episodes: "1,2", seasons: "1,2" },
  ]);
  expect(seriesStreams(show, [], [], manual)).toEqual([]);
});

it("puts exact episodes in the initial show plan, including when the sheet opens later", () => {
  const show = { inLibrary: true, id: 42 };
  for (const requested of [false, true]) {
    expect(seriesStreams(show, [7, 8, 9], [2], { prefetch: true, requested })).toEqual([
      { kind: "tv", id: "42", show: "1", episodes: "7,8,9", seasons: "2" },
    ]);
  }
});

it.each([{ prefetch: true, requested: false }, { prefetch: false, requested: true }])(
  "focuses the selected season while keeping show coverage with %o",
  (options) => {
    const show = { inLibrary: true, id: 42 };
    const broad = { kind: "tv", id: "42", show: "1" };
    expect(seriesStreams(show, [1, 2, 3, 4, 5, 6], [1, 3, 5], options)).toEqual([broad]);
    expect(seriesStreams(show, [31, 32, 33, 34], [3], options)).toEqual([{ ...broad, seasons: "3" }]);
    expect(seriesStreams(show, [51, 52, 53, 54, 55, 56], [5], options)).toEqual([{ ...broad, seasons: "5" }]);
  },
);

it("uses the season for discovery episodes without a library ID", () => {
  const preview = { inLibrary: false, id: 0, tmdbId: 33 };
  expect(seriesStreams(preview, [-10001], [1], { prefetch: false, requested: true })).toEqual([
    { kind: "tv", tvdb: "0", tmdb: "33", seasons: "1" },
  ]);
  expect(seriesStreams(preview, [-10001], [1], { prefetch: true, requested: false })).toEqual([
    { kind: "tv", tvdb: "0", tmdb: "33", show: "1", seasons: "1" },
  ]);
});

it("keeps a planned show and replaces only the selection as seasons change", () => {
  const show = { inLibrary: true, id: 42 };
  const early = { prefetch: true, requested: false };
  const [base] = seriesStreams(show, [], [], early);
  const active = new Map([[JSON.stringify(base), { params: base, indexers: new Map() }]]);
  const third = seriesStreams(show, [31, 32, 33, 34], [3], early);
  const fifth = seriesStreams(show, [51, 52, 53, 54], [5], early);
  expect(searchStreams(third, active)).toEqual(third);

  active.get(JSON.stringify(base))!.indexers.set(1, {});
  const following = searchStreams(third, active);
  expect(following).toEqual([base, { ...base, show: "open", seasons: "3" }]);
  active.set(JSON.stringify(following[1]), { params: following[1], indexers: new Map() });
  expect(searchStreams(fifth, active)).toEqual([base, { ...base, show: "open", seasons: "5" }]);
  expect(searchStreams(seriesStreams(show, [51], [5], early), active)).toEqual([
    base, { ...base, show: "open", episodes: "51", seasons: "5" },
  ]);
  expect(searchStreams([base], active)).toEqual([base]);
  expect(searchStreams([], active)).toEqual([]);
});

it("keeps an initially focused show and never counts its exact episodes twice", () => {
  const show = { kind: "tv", id: "42", show: "1" };
  const base = { ...show, episodes: "11", seasons: "1" };
  const indexers = new Map([[1, { name: "ix", queries: 5, answered: 2, errors: [] }]]);
  const active = new Map([[JSON.stringify(base), { params: base, indexers }]]);
  expect(searchStreams([{ ...show, seasons: "3" }], active)).toEqual([base, { ...show, show: "open", seasons: "3" }]);
  expect(searchStreams([{ ...base, episodes: "11,12" }], active)).toEqual([base, { ...base, show: "open", episodes: "12" }]);
  expect(searchStreams([show], active)).toEqual([base]);
  expect(searchStreams([base], active)).toEqual([base]);
  const other = { ...show, id: "43", seasons: "3" };
  expect(searchStreams([other], active)).toEqual([other]);
});

it("reuses a completed show for regular seasons but still requests specials and exact episodes", () => {
  const base = { kind: "tv", id: "42", show: "1" };
  const indexers = new Map([[1, { name: "ix", queries: 3, answered: 3, errors: [] }]]);
  const active = new Map([[JSON.stringify(base), { params: base, indexers, end: "done" as const }]]);
  const season = { ...base, seasons: "2" };
  expect(searchStreams([season], active)).toEqual([base]);
  expect(searchStreams([{ ...base, seasons: "0" }], active)).toHaveLength(2);
  expect(searchStreams([{ ...season, episodes: "7" }], active)).toHaveLength(2);
  expect(searchStreams([season], new Map([[JSON.stringify(base), { params: base, indexers, end: "error" }]]))).toEqual([season]);
  expect(searchStreams([season], new Map())).toEqual([season]);
});

it.each([{ id: 0, path: "S01E01-E02.mkv", size: 20 }, { id: 42, path: "", size: 20 }])("counts a shared file once and warns about unselected siblings %o", (file) => {
  const a = { ...first, file };
  const b = { ...second, file };
  expect(episodeFiles([a], [a, b])).toEqual({ count: 1, size: 20, unknown: false, siblings: [b] });
  expect(episodeFiles([a, b])).toEqual({ count: 1, size: 20, unknown: false, siblings: [] });
});

it("flags unavailable file details without treating unrelated episodes as siblings", () => {
  expect(episodeFiles([first], [first, second])).toEqual({ count: 0, size: 0, unknown: true, siblings: [] });
});
