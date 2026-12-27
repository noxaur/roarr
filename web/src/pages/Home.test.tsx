import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, expect, it, vi } from "vitest";
import { ConfirmProvider } from "@/components/Confirm";
import { TooltipProvider } from "@/components/ui/tooltip";
import { Router } from "@/lib/router";
import { ShellCtx } from "@/lib/shell";
import type { LibraryItem } from "@/lib/api";
import { Home, missingRequest } from "./Home";

const shelf = {
  library: Array.from({ length: 321 }, (_, id) => ({
    kind: "tv", key: `tv:${id}`, id, title: `Show ${id}`, monitored: true, have: 1, total: 1,
  })),
  libraryErrors: {},
  pinned: new Set<string>(),
  libraryLoaded: false,
  activity: [],
};
vi.mock("@/lib/store", () => ({ useStore: () => shelf }));

function render(kind?: "tv" | "movie") {
  vi.stubGlobal("location", new URL("http://localhost/"));
  vi.stubGlobal("localStorage", { getItem: () => null });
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

afterEach(() => vi.unstubAllGlobals());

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
