import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, expect, it, vi } from "vitest";
import { ConfirmProvider } from "@/components/Confirm";
import { TooltipProvider } from "@/components/ui/tooltip";
import { Router } from "@/lib/router";
import { ShellCtx } from "@/lib/shell";
import type { LibraryItem } from "@/lib/api";
import { Home, missingRequest } from "./Home";

const library = Array.from({ length: 321 }, (_, id) => ({
  kind: "tv", key: `tv:${id}`, id, title: `Show ${id}`, monitored: true, have: 1, total: 1,
}));
const shelf = {
  library,
  libraryErrors: {},
  pinned: new Set<string>(),
  libraryLoaded: false,
  activity: [],
};
vi.mock("@/lib/store", () => ({ useStore: () => shelf }));

function render(kind?: "tv" | "movie", view = "grid") {
  vi.stubGlobal("location", new URL("http://localhost/"));
  vi.stubGlobal("localStorage", { getItem: (key: string) => key === "roarr.view" ? view : null });
  return renderToStaticMarkup(
    <Router>
      <ShellCtx.Provider value={{ openSearch: vi.fn(), toggleDownloads: vi.fn(), openShortcuts: vi.fn() }}>
        <ConfirmProvider>
          <TooltipProvider>
            <Home kind={kind} />
          </TooltipProvider>
        </ConfirmProvider>
      </ShellCtx.Provider>
    </Router>,
  );
}

afterEach(() => {
  shelf.library = library;
  shelf.libraryLoaded = false;
  vi.unstubAllGlobals();
});

it("shows a bounded, actionable shelf but enables Select all only on the complete library", () => {
  const selectAll = (html: string) => html.match(/<button\b.*?<\/button>/gs)?.find((button) => button.includes("Select all"));
  const preview = render();
  expect(preview).toContain('aria-description="1 of 320"');
  expect(preview.match(/data-sel=/g)!.length).toBeLessThan(64);
  expect(preview).toContain('href="/tv/1"');
  expect(selectAll(preview)).toContain('disabled=""');
  const movies = render("movie");
  expect(movies).toContain("Loading titles");
  expect(movies).not.toContain("Nothing matches");
  shelf.libraryLoaded = true;
  const complete = render();
  expect(complete).toContain('aria-description="1 of 321"');
  expect(complete.match(/data-sel=/g)!.length).toBeLessThan(64);
  const list = render("tv", "list");
  expect(list).toContain('aria-rowcount="322"');
  expect(list).toContain('aria-rowindex="2"');
  expect(list.match(/data-sel=/g)!.length).toBeLessThan(64);
  expect(selectAll(complete)).not.toContain('disabled=""');
  expect(render("movie")).toContain("Nothing matches");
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
