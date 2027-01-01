// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, expect, it, vi } from "vitest";
import { ConfirmProvider } from "@/components/Confirm";
import { TooltipProvider } from "@/components/ui/tooltip";
import { Router } from "@/lib/router";
import { ShellCtx } from "@/lib/shell";
import { createActivityFeed } from "@/lib/activity";
import type { ActivityItem, LibraryItem } from "@/lib/api";
import { Home, missingRequest } from "./Home";

const library = Array.from({ length: 321 }, (_, id) => ({
  kind: "tv", key: `tv:${id}`, id, title: `Show ${id}`, monitored: true, have: 1, total: 1,
}));
const shelf = {
  library,
  libraryErrors: {},
  pinned: new Set<string>(),
  libraryLoaded: false,
  activityFeed: createActivityFeed(),
};
vi.mock("@/lib/store", () => ({ useStore: () => shelf }));

function render(kind?: "tv" | "movie", view = "grid") {
  vi.stubGlobal("location", new URL("http://localhost/"));
  vi.stubGlobal("localStorage", { getItem: (key: string) => key === "roarr.view" ? view : null });
  return renderToStaticMarkup(home(kind));
}

function home(kind?: "tv" | "movie") {
  return (
    <Router>
      <ShellCtx.Provider value={{ openSearch: vi.fn(), toggleDownloads: vi.fn(), openShortcuts: vi.fn() }}>
        <ConfirmProvider>
          <TooltipProvider>
            <Home kind={kind} />
          </TooltipProvider>
        </ConfirmProvider>
      </ShellCtx.Provider>
    </Router>
  );
}

afterEach(() => {
  shelf.library = library;
  shelf.libraryLoaded = false;
  shelf.activityFeed = createActivityFeed();
  vi.unstubAllGlobals();
});

it("shows a bounded, actionable shelf but enables Select all only on the complete library", () => {
  const selectAll = (html: string) => html.match(/<button\b.*?<\/button>/gs)?.find((button) => button.includes("Select all"));
  const preview = render();
  expect(preview.match(/data-sel=/g)).toHaveLength(320);
  expect(preview).toContain('href="/tv/1"');
  expect(selectAll(preview)).toContain('disabled=""');
  const movies = render("movie");
  expect(movies).toContain("Loading titles");
  expect(movies).not.toContain("Nothing matches");
  shelf.libraryLoaded = true;
  const complete = render();
  expect(complete.match(/data-sel=/g)).toHaveLength(shelf.library.length);
  expect(selectAll(complete)).not.toContain('disabled=""');
  expect(render("movie")).toContain("Nothing matches");
});

it("keeps every title in native link order through scrolling and view changes", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("localStorage", { getItem: () => null, setItem: vi.fn() });
  let notify: (entries: Partial<IntersectionObserverEntry>[]) => void;
  vi.stubGlobal("IntersectionObserver", class {
    constructor(callback: typeof notify) { notify = callback; }
    observe() {}
    unobserve() {}
  });
  shelf.libraryLoaded = true;
  const container = document.body.appendChild(document.createElement("div"));
  const root = createRoot(container);
  const links = () => [...container.querySelectorAll<HTMLAnchorElement>("a[data-sel]")];
  try {
    await act(async () => root.render(home()));
    const last = links().at(-1)!;
    act(() => last.focus());
    for (const view of ["Grid", "List"]) {
      expect(container.querySelector('[aria-checked=true][aria-label="' + view + ' (V)"]')).toBeTruthy();
      const titles = links();
      expect(titles.map(a => a.pathname)).toEqual(library.map(it => `/tv/${it.id}`));
      for (const [index, a] of titles.entries()) {
        expect(a.getAttribute("role")).toBeNull();
        expect(a.getAttribute("aria-label")).toBe(`${library[index].title}, Show, On disk`);
        expect(a.textContent).toContain(library[index].title);
        expect(a.tabIndex).toBe(0);
      }
      expect(last.closest(".select-none")).toBeNull();
      const text = last.querySelector<HTMLElement>("[title]")!;
      expect(text.tabIndex).toBe(-1);
      expect(text.getAttribute("aria-hidden")).toBe("true");
      text.scrollLeft = 50;
      text.dispatchEvent(new Event("scroll"));
      expect(text.style.textOverflow).toBe("clip");
      const tick = last.querySelector<HTMLElement>("[data-tick]")!;
      act(() => tick.click());
      expect(last.getAttribute("aria-label")).toContain("selected");
      for (const isIntersecting of [true, false]) {
        act(() => notify([{ target: last, isIntersecting }]));
        expect(links().at(-1)).toBe(last);
        expect(document.activeElement).toBe(last);
        expect(!!last.querySelector("[data-title]")).toBe(isIntersecting);
        expect(last.querySelector("[data-tick]")).toBe(tick);
        expect(!!tick.querySelector("svg")).toBe(isIntersecting);
        expect(!!tick.querySelector(".transition-opacity")).toBe(view === "Grid" && isIntersecting);
      }
      act(() => tick.click());
      if (view === "Grid") {
        const scroll = vi.spyOn(last, "scrollIntoView");
        act(() => { last.dispatchEvent(new KeyboardEvent("keydown", { key: "v", bubbles: true })); });
        expect(scroll).not.toHaveBeenCalled();
      }
    }
    act(() => { last.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowUp", bubbles: true })); });
    expect(document.activeElement).toBe(links().at(-2));
  } finally {
    act(() => root.unmount());
    container.remove();
  }
});

it("bounds drag measurements to nearby rows and follows the shelf through a reflow", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("localStorage", { getItem: () => null, setItem: vi.fn() });
  shelf.libraryLoaded = true;
  const container = document.body.appendChild(document.createElement("div"));
  const root = createRoot(container);
  let reads = 0;
  const layout = (columns: number) => {
    const links = [...container.querySelectorAll<HTMLAnchorElement>("a[data-sel]")];
    links.forEach((link, i) => {
      link.getBoundingClientRect = () => {
        reads++;
        return new DOMRect(20 + (i % columns) * 40, 200 + (Math.floor(i / columns) - 80) * 50 - window.scrollY, 40, 50);
      };
    });
    return links;
  };
  const mouse = (target: EventTarget, type: string, clientX: number, clientY: number) => {
    act(() => { target.dispatchEvent(new MouseEvent(type, { bubbles: true, cancelable: true, ctrlKey: true, clientX, clientY })); });
  };
  const move = (x: number, y: number) => {
    reads = 0;
    mouse(window, "mousemove", x, y);
    expect(reads).toBeLessThan(24);
    return [...container.querySelectorAll<HTMLElement>('a[aria-label$=", selected"]')].map(a => a.dataset.sel);
  };
  try {
    await act(async () => root.render(home()));
    const grid = layout(3);
    mouse(grid[0], "click", 0, 0);
    mouse(grid[245], "mousedown", 100, 250);
    expect(move(60, 200)).toEqual(["tv:0", "tv:241"]);
    expect(move(140, 300)).toEqual(["tv:0", "tv:245"]);

    shelf.library = library.toReversed();
    await act(async () => root.render(home()));
    act(() => { document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "v", bubbles: true })); });
    layout(1);
    window.scrollTo(0, 50);
    expect(move(20, 150)).toEqual(["tv:240", "tv:0"]);
  } finally {
    mouse(window, "mouseup", 20, 150);
    window.scrollTo(0, 0);
    act(() => root.unmount());
    container.remove();
  }
});

it("updates an active poster without revisiting the shelf until a download enters or leaves", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("localStorage", { getItem: () => null, setItem: vi.fn() });
  shelf.library = library.slice(0, 3);
  shelf.libraryLoaded = true;
  const container = document.body.appendChild(document.createElement("div"));
  const root = createRoot(container);
  const row = { id: "a", status: "downloading", href: "/tv/1", progress: 0.4 } as ActivityItem;
  const update = (...rows: ActivityItem[]) => act(() => shelf.activityFeed.update(rows, {}));
  const pinned = vi.spyOn(shelf.pinned, "has");
  try {
    await act(async () => root.render(home()));
    await update(row);
    const link = container.querySelector<HTMLAnchorElement>('a[href="/tv/1"]')!;
    const progress = () => link.querySelector('[role="progressbar"]')?.getAttribute("aria-valuenow");
    expect(progress()).toBe("40");
    pinned.mockClear();
    await update({ ...row, speed: 500 });
    await update({ ...row, progress: 0.8 });
    expect(progress()).toBe("80");
    await update({ ...row, progress: 0 });
    expect(progress()).toBe("5");
    expect(pinned).not.toHaveBeenCalled();

    act(() => container.querySelector<HTMLButtonElement>('[title="Downloading (3)"]')!.click());
    expect(container.querySelectorAll("a[data-sel]")).toHaveLength(1);
    expect(container.querySelector("a[data-sel]")).toBe(link);
    await update();
    expect(container.querySelector("a[data-sel]")).toBeNull();
  } finally {
    pinned.mockRestore();
    act(() => root.unmount());
    container.remove();
  }
});

it("keeps the fourth filter shortcut and reports no files on an unmonitored show with no aired episodes", () => {
  shelf.library = [{ ...library[0], have: 0, total: 0, monitored: false }];
  shelf.libraryLoaded = true;
  const html = render("tv", "list");
  expect(html).toContain('title="Not monitored (4)"');
  expect(html).toContain(">No files<");
  expect(html).not.toContain(">On disk<");
});

const show: LibraryItem = { kind: "tv", key: "tv:7", id: 7, title: "Alpha", monitored: true, have: 1, total: 3 };

it("asks for monitored gaps even when another episode is downloading", () => {
  for (const active of [true, false]) {
    expect(missingRequest(show, active)).toEqual({ kind: "tv", seriesId: 7, missingOnly: true });
  }
  expect(missingRequest({ ...show, have: 3 }, false)).toBeUndefined();
});

it("never starts a second download for an active movie", () => {
  const film = { ...show, kind: "movie" as const, tmdbId: 42, have: 0, total: 1 };
  expect(missingRequest(film, true)).toBeUndefined();
  expect(missingRequest(film, false)).toEqual({ kind: "movie", movies: [42] });
});
