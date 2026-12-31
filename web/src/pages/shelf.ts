import { useLayoutEffect, useRef, useState } from "react";
import type { LibraryItem } from "@/lib/api";
import { cellCounts } from "@/lib/cells";
import type { Box } from "@/lib/select";

export const POSTER_CELLS = 26;

interface Column {
  left: number;
  right: number;
  height: number;
  perLine: number;
}

export function shelfLayout(items: LibraryItem[], columns: Column[], gap: number, bleed: number, line: number) {
  const offsets = [0];
  const width = columns.length;
  for (let i = 0; i < items.length; i += width) {
    let height = 0;
    for (let j = 0; j < width && i + j < items.length; j++) {
      const col = columns[j];
      const cells = line ? cellCounts(0, items[i + j].total, POSTER_CELLS).cells : 1;
      height = Math.max(height, col.height + Math.floor((cells - 1) / col.perLine) * line);
    }
    offsets.push(offsets.at(-1)! + height + gap);
  }

  function rowAt(y: number) {
    let lo = 0, hi = offsets.length - 1;
    while (lo + 1 < hi) {
      const mid = (lo + hi) >> 1;
      if (offsets[mid] <= y) lo = mid;
      else hi = mid;
    }
    return lo;
  }

  function intersect(box: Box, selected: Set<string>) {
    const bottom = box.y + box.h;
    for (let row = rowAt(box.y - bleed); row < offsets.length - 1 && offsets[row] - bleed < bottom; row++) {
      if (offsets[row + 1] - gap + bleed <= box.y) continue;
      columns.forEach(({ left, right }, col) => {
        const item = items[row * width + col];
        if (item && right > box.x && left < box.x + box.w) selected.add(item.key);
      });
    }
  }

  return { offsets, gap, width, rowAt, intersect };
}

function measure(body: HTMLElement, items: LibraryItem[], grid: boolean) {
  const links = body.querySelectorAll<HTMLElement>("[data-sel]");
  const first = links[0].getBoundingClientRect();
  if (!grid) return shelfLayout(items, [{ left: first.left, right: first.right, height: first.height, perLine: 1 }], 0, 0, 0);

  // Far from the viewport Chromium rounds away subpixels. Measure the
  // closest full row so that error doesn't accumulate down the shelf.
  const rects = Array.from(links, (link) => link.getBoundingClientRect());
  const count = rects.filter((r) => r.top === first.top).length;
  let start = 0;
  for (let i = count; i + count <= links.length; i++) {
    if (rects[i].top === rects[i + count - 1].top && Math.abs(rects[i].top) < Math.abs(rects[start].top)) start = i;
  }
  const bleed = -parseFloat(getComputedStyle(links[0]).marginTop);
  const gap = parseFloat(getComputedStyle(body).rowGap);
  const columns: Column[] = [];
  let line = 0;
  for (let i = start; i < start + count; i++) {
    const rect = rects[i];
    const strip = links[i].querySelector("[data-cells]")!;
    const cell = strip.firstElementChild!;
    const cellGap = parseFloat(getComputedStyle(strip).gap);
    const cellSize = cell.getBoundingClientRect().width;
    line = cellSize + cellGap;
    const { top, width } = strip.getBoundingClientRect();
    columns.push({
      left: rect.left, right: rect.right,
      height: top - rect.top - bleed + cellSize,
      perLine: Math.max(1, Math.floor((width + cellGap) / line)),
    });
  }
  return shelfLayout(items, columns, gap, bleed, line);
}

type Layout = ReturnType<typeof shelfLayout>;
const INITIAL = 16;

export function useShelfWindow(items: LibraryItem[], gridMin: number, cursor: string | null) {
  const body = useRef<HTMLDivElement>(null);
  const [viewport, setViewport] = useState<{ layout: Layout; start: number; end: number; header: number }>();
  const [focused, setFocused] = useState<string | null>(null);

  useLayoutEffect(() => {
    const el = body.current;
    if (!el) return;
    let layout: Layout;
    let header: number;
    const scroll = () => {
      const top = -el.getBoundingClientRect().top;
      const start = layout.rowAt(top - innerHeight);
      const end = layout.rowAt(top + 2 * innerHeight) + 1;
      setViewport((prev) => prev?.layout === layout && prev.start === start && prev.end === end ? prev : { layout, start, end, header });
    };
    const resize = () => {
      layout = measure(el, items, !!gridMin);
      header = !gridMin && el.previousElementSibling?.clientHeight ? 1 : 0;
      scroll();
    };
    resize();
    const observer = new ResizeObserver(resize);
    observer.observe(el);
    addEventListener("resize", resize);
    addEventListener("scroll", scroll);
    return () => {
      observer.disconnect();
      removeEventListener("resize", resize);
      removeEventListener("scroll", scroll);
    };
  }, [items, gridMin]);

  useLayoutEffect(() => {
    if (focused && document.activeElement === document.body) {
      body.current?.querySelector<HTMLElement>(`[data-sel="${CSS.escape(focused)}"]`)?.focus({ preventScroll: true });
    }
  }, [gridMin]);

  function intersect(box: Box, selected: Set<string>) {
    if (!viewport || !body.current) return;
    viewport.layout.intersect({ ...box, y: box.y - body.current.getBoundingClientRect().top }, selected);
  }

  const entries: (number | { space: number })[] = [];
  if (!viewport || items.length <= INITIAL) {
    for (let i = 0; i < Math.min(items.length, INITIAL); i++) entries.push(i);
  } else {
    const { layout: { offsets, width, gap }, start, end } = viewport;
    const last = offsets.length - 2;
    // Leave the ends in the tab order, a full first row for measurement
    // after resizing, and the focused link and its neighbours for Tab.
    const ranges = [[0, Math.ceil(INITIAL / width)], [start, end], [last, last + 1]];
    for (const key of new Set([cursor, focused])) {
      if (!key) continue;
      const row = Math.floor(items.findIndex((it) => it.key === key) / width);
      if (row >= 0 && row <= last) ranges.push([row - 1, row + 2]);
    }
    let next = 0;
    for (const [from, to] of ranges.sort((a, b) => a[0] - b[0])) {
      if (from > next) entries.push({ space: offsets[from] - offsets[next] - gap });
      for (let i = Math.max(next, from) * width; i < Math.min(items.length, to * width); i++) entries.push(i);
      next = Math.max(next, to);
    }
  }

  return { body, entries, intersect, setFocused, columns: viewport?.layout.width ?? 1, header: viewport?.header ?? 1 };
}
