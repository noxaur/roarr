import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, expect, it, vi } from "vitest";
import { Router } from "@/lib/router";
import { ShellCtx } from "@/lib/shell";
import { Nav } from "./Nav";

const shelf = {
  activity: [],
  verify: [],
  pendingRequests: null as number | null,
};
vi.mock("@/lib/store", async (load) => ({ ...await load<typeof import("@/lib/store")>(), useStore: () => shelf }));

afterEach(() => vi.unstubAllGlobals());

function renderNav(path: string, requests: number | null) {
  shelf.pendingRequests = requests;
  vi.stubGlobal("location", new URL(path, "http://localhost"));
  return renderToStaticMarkup(
    <Router>
      <ShellCtx.Provider value={{ openSearch: vi.fn(), toggleDownloads: vi.fn(), openShortcuts: vi.fn() }}>
        <Nav authMode="none" />
      </ShellCtx.Provider>
    </Router>,
  );
}

function render(path: string, requests: number | null) {
  return renderNav(path, requests).split("</aside>")[0];
}

it.each([["/search", "Search"], ["/tv/1", "Shows"], ["/movie/12", "Movies"], ["/activity", "Downloads"], ["/settings", "Admin"]])(
  "marks the current sidebar section for %s",
  (path, label) => {
    const links = render(path, null).match(/<a\b.*?<\/a>/gs) ?? [];
    const current = links.filter((link) => link.includes('aria-current="page"'));
    expect(current).toHaveLength(1);
    expect(current[0].replace(/<[^>]+>/g, "")).toBe(label);
  },
);

it("only shows Requests when configured and badges pending requests", () => {
  expect(render("/", null)).not.toContain('href="/requests"');
  expect(render("/", 0)).toContain('href="/requests"');
  expect(render("/", 3).replace(/<[^>]+>/g, "")).toContain("Requests3");
});

it("keeps the desktop navigation compact with no sidebar toggle", () => {
  const sidebar = render("/shows", 3);
  expect(sidebar).not.toMatch(/aria-label="(Expand|Collapse) sidebar"/);
  expect(sidebar).toContain('href="/search"');
  expect(sidebar).not.toContain("Edit icon bounce");
  expect(sidebar).toContain('aria-label="Toggle downloads"');
});

it("uses the same artwork for each shared desktop and mobile destination", () => {
  const [desktop, mobile] = renderNav("/shows", 2).split("</aside>");
  const icons = (html: string) => html.split("<nav ")[1].match(/<span [^>]*class="nav-lion [^>]*>/g) ?? [];
  expect(new Set(icons(desktop)).size).toBe(7);
  const [search, library, , , downloads, requests, admin] = icons(desktop);
  expect(icons(mobile)).toEqual([library, search, downloads, requests, admin]);
});
