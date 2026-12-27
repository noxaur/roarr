import { expect, it } from "vitest";
import type { EpisodeDetail } from "@/lib/api";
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
    { kind: "tv", id: "42", episodes: "1,2" },
    { kind: "tv", id: "42", seasons: "1,2" },
  ]);
  expect(seriesStreams(show, [1, 2, 3, 4], [1], manual)).toEqual([{ kind: "tv", id: "42", show: "1" }]);
});

it("starts the show and exact episode searches together when Search early is on", () => {
  expect(seriesStreams({ inLibrary: true, id: 42 }, [7], [2], { prefetch: true, requested: false })).toEqual([
    { kind: "tv", id: "42", show: "1" },
    { kind: "tv", id: "42", episodes: "7" },
  ]);
});

it("uses the season for discovery episodes without a library ID", () => {
  const preview = { inLibrary: false, id: 0, tmdbId: 33 };
  expect(seriesStreams(preview, [-10001], [1], { prefetch: false, requested: true })).toEqual([
    { kind: "tv", tvdb: "0", tmdb: "33", seasons: "1" },
  ]);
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
