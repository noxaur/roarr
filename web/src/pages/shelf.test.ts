import { expect, it } from "vitest";
import type { LibraryItem } from "@/lib/api";
import { shelfLayout } from "./shelf";

function title(id: number, total = 1): LibraryItem {
  return { id, kind: "tv", key: `tv:${id}`, title: `Title ${id}`, have: 0, total, monitored: true };
}

const columns = [
  { left: 8, right: 180, height: 280.5, perLine: 13 },
  { left: 188, right: 360, height: 280.5, perLine: 13 },
];

it("uses the tallest strip in each row, including grouped episodes and a partial final row", () => {
  const items = [title(1), title(2, 26), title(3, 13), title(4), title(5, 50)];
  const grid = shelfLayout(items, columns, 32, 8, 12);
  expect(grid.offsets).toEqual([0, 324.5, 637, 961.5]);
  expect(grid.rowAt(-200)).toBe(0);
  expect(grid.rowAt(324.5)).toBe(1);
  expect(grid.rowAt(5000)).toBe(2);

  const resized = shelfLayout(items, [{ ...columns[0], perLine: 26 }], 32, 8, 12);
  expect(resized.rowAt(637)).toBe(2);
  expect(resized.offsets.at(-1)).toBe(1562.5);
});

it("hits the same padded links as a marquee crossing unmounted rows, excluding gaps", () => {
  const items = Array.from({ length: 5001 }, (_, i) => title(i));
  const grid = shelfLayout(items, columns, 32, 8, 12);
  const selected = new Set(["kept"]);
  grid.intersect({ x: 181, y: 0, w: 6, h: 800000 }, selected);
  grid.intersect({ x: 0, y: 289, w: 360, h: 15 }, selected);
  expect([...selected]).toEqual(["kept"]);
  grid.intersect({ x: 25, y: 288, w: 155, h: 781000 }, selected);
  expect(selected.size).toBe(2502);
  expect(selected.has("tv:0")).toBe(true);
  expect(selected.has("tv:4999")).toBe(false);
  expect(selected.has("tv:5000")).toBe(true);
});

it("finds the final list rows without counting the table header as a title", () => {
  const items = Array.from({ length: 5000 }, (_, i) => title(i, 120));
  const list = shelfLayout(items, [{ left: 16, right: 374, height: 48, perLine: 1 }], 0, 0, 0);
  expect(list.rowAt(239952)).toBe(4999);
  const selected = new Set<string>();
  list.intersect({ x: 20, y: 239904, w: 10, h: 96 }, selected);
  expect([...selected]).toEqual(["tv:4998", "tv:4999"]);
});
