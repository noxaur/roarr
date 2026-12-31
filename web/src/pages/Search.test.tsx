// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, expect, it, vi } from "vitest";
import { api, type DiscoverItem, type LibraryItem } from "@/lib/api";
import { forget, put } from "@/lib/cache";
import { Router } from "@/lib/router";
import { TooltipProvider } from "@/components/ui/tooltip";
import { SearchPage, useTitleSearch } from "./Search";

const shelf = { library: [] as LibraryItem[], libraryLoaded: true, reloadActivity: vi.fn(), reloadLibrary: vi.fn() };
vi.mock("@/lib/store", () => ({ useStore: () => shelf }));

const local: LibraryItem = { key: "tv:7", kind: "tv", id: 7, title: "Dune", year: 2000, have: 2, total: 3, monitored: true };
const show: DiscoverItem = { kind: "tv", tmdbId: 8, title: "Dune", inLibrary: true, libraryId: 7, rating: 7.16, poster: "/cover.jpg", overview: "A miniseries." };
const movie: DiscoverItem = { kind: "movie", tmdbId: 8, title: "Dune", year: 2021, inLibrary: false, rating: 8.1 };

function Page() {
  return <SearchPage {...useTitleSearch()} />;
}

function render(query: string, results?: DiscoverItem[]) {
  vi.stubGlobal("location", new URL("/search" + query, "http://localhost"));
  if (results) put("discover:dune", { results });
  return renderToStaticMarkup(
    <Router>
      <TooltipProvider>
        <Page />
      </TooltipProvider>
    </Router>,
  );
}

afterEach(() => {
  shelf.library = [];
  forget("discover:");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it("prevents a second Get after confirmation while the library catches up", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("location", new URL("http://localhost/search?q=Dune"));
  put("discover:dune", { results: [movie] });
  const auto = vi.spyOn(api, "auto").mockResolvedValue({
    grabs: [{ release: "Dune", fills: 1, result: { ok: true, message: "sent" } }], message: "sent", waitedMs: 0,
  });
  const host = document.createElement("div");
  const root = createRoot(host);
  try {
    await act(async () => root.render(<Router><TooltipProvider><Page /></TooltipProvider></Router>));
    await act(async () => host.querySelector<HTMLButtonElement>('button[aria-label="Get Dune (2021)"]')!.click());
    await act(async () => {
      host.querySelector("input")!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
    });
    expect(auto).toHaveBeenCalledTimes(1);
    expect(host.textContent).toContain("Sent");
  } finally {
    act(() => root.unmount());
  }
});

it("shows the rated library immediately while discovery is pending", () => {
  shelf.library = [{ ...local, rating: 8.3, aliases: ["Arrakis"] }];
  const html = render("?q=Arrakis");
  expect(html).toContain('aria-label="Title search"');
  expect(html).toContain('aria-label="Find a show or movie"');
  expect(html).toContain('href="/tv/7"');
  expect(html).toContain("8.3");
  expect(html).toContain("Searching");
  expect(html).not.toContain("No matches");
  expect(render("?q=D")).not.toContain("Searching");
});

it("enriches the library match and keeps the movie of the same name separate", () => {
  shelf.library = [local];
  const html = render("?q=Dune&view=list", [show, movie]);
  expect(html.match(/href="\/tv\/7"/g)).toHaveLength(1);
  expect(html).toContain('src="/cover.jpg"');
  expect(html).toContain("A miniseries.");
  expect(html).toContain("7.2");
  expect(html).toContain('href="/movie/tmdb/8"');
  expect(html.match(/aria-label="Get Dune \(2021\)"/g)).toHaveLength(1);
  expect(html).toContain("8.1");
  expect(html).toContain("In library");
});

it("names the movie year on each Get button for remakes", () => {
  const html = render("?q=Dune", [movie, { ...movie, tmdbId: 9, year: 1984 }]);
  expect(html).toContain('aria-label="Get Dune (2021)"');
  expect(html).toContain('aria-label="Get Dune (1984)"');
});

it("scopes local and catalog titles and keeps requested shows actionable without inventing a score", () => {
  shelf.library = [local];
  const requested = { ...show, inLibrary: false, libraryId: undefined, title: "Dune Origins", tmdbId: 10, rating: 0, requested: true };
  const movies = render("?q=dune&kind=movie", [requested, movie]);
  expect(movies).not.toContain('href="/tv/');
  expect(movies).toContain('href="/movie/tmdb/8"');
  const shows = render("?q=dune&kind=tv");
  expect(shows).toContain('href="/tv/tvdb/0?tmdb=10"');
  expect(shows).toContain("Requested");
  expect(shows).not.toContain("out of 10");
  expect(shows).not.toContain("Get Dune");
  expect(render("?q=other")).not.toContain("Dune Origins");
});

it("does not show an empty result before a library preview completes", () => {
  shelf.libraryLoaded = false;
  try {
    expect(render("?q=dune", [])).toContain("Loading library");
  } finally {
    shelf.libraryLoaded = true;
  }
  expect(render("?q=dune")).toContain("No matches");
});

it("recognizes a newly added movie before the cached catalog answer catches up", () => {
  shelf.library = [{ ...local, kind: "movie", key: "movie:7", tmdbId: movie.tmdbId }];
  const html = render("?q=Dune", [movie]);
  expect(html).toContain('href="/movie/7"');
  expect(html).not.toContain('href="/movie/tmdb/8"');
  expect(html).not.toContain("Get Dune");
});

it("offers the rest of broad local matches without mounting them on each keystroke", () => {
  shelf.library = Array.from({ length: 100 }, (_, id) => ({ ...local, key: "tv:" + id, id }));
  const html = render("?q=Dune", []);
  expect(html.match(/href="\/tv\//g)).toHaveLength(24);
  expect(html).toContain("Show more from your library");
  expect(render("?q=Dune&page=2").match(/href="\/tv\//g)).toHaveLength(48);
});
