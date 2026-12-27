import { expect, it } from "vitest";
import type { EpisodeDetail } from "@/lib/api";
import { episodeFiles } from "./Series";

const first: EpisodeDetail = { id: 10001, season: 1, number: 1, title: "One", aired: true, hasFile: true, monitored: true };
const second = { ...first, id: 10002, number: 2 };

it.each([{ id: 0, path: "S01E01-E02.mkv", size: 20 }, { id: 42, path: "", size: 20 }])("counts a shared file once and warns about unselected siblings %o", (file) => {
  const a = { ...first, file };
  const b = { ...second, file };
  expect(episodeFiles([a], [a, b])).toEqual({ count: 1, size: 20, unknown: false, siblings: [b] });
  expect(episodeFiles([a, b])).toEqual({ count: 1, size: 20, unknown: false, siblings: [] });
});

it("flags unavailable file details without treating unrelated episodes as siblings", () => {
  expect(episodeFiles([first], [first, second])).toEqual({ count: 0, size: 0, unknown: true, siblings: [] });
});
